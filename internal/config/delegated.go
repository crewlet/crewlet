package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// DelegatedDecisions is which requests agent seats decide in a person's place, within
// the engine's rules (ADR-0125, internal/delegated). Absent or disabled, every
// request waits on a person as it always did; turning it off sends every
// request still with a delegate to people.
type DelegatedDecisions struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty" desc:"Turn delegated decisions on. Off puts every request to people at once, and keeps the rules."`

	Rules []DelegatedRule `yaml:"rules,omitempty" json:"rules,omitempty" desc:"Which kinds of request which agent seats decide, and who an escalation is put to. A kind is in at most one rule. At most 16."`

	// THE LIMITS every delegate is held to (delegated.Limits): each moves
	// within its range (settingRanges) and none switches off. POINTERS, so a
	// written zero is refused by the range rather than read as the default.

	DeadlineSeconds *float64 `yaml:"deadline_seconds,omitempty" json:"deadline_seconds,omitempty" desc:"How long a request waits on its delegates before it goes to people: 300 to 1800 seconds. Empty is 900 (15 minutes)."`

	AllowsPerHour *int `yaml:"allows_per_hour,omitempty" json:"allows_per_hour,omitempty" desc:"How many requests of one kind one delegate may allow in one clock hour (UTC), counted across the fleet; past it, requests go to people: 1 to 60. Empty is 30."`

	ServerAllowsPerHour *int `yaml:"server_allows_per_hour,omitempty" json:"server_allows_per_hour,omitempty" desc:"How many commands delegates may allow on one server in one clock hour (UTC), counted across the fleet; past it, commands go to people: 1 to 60. Empty is 10."`
}

// Limits are the limits the engine holds every delegate to: each the
// document's value, or the engine's default where it sets none.
func (d DelegatedDecisions) Limits() delegated.Limits {
	l := delegated.DefaultLimits()
	if d.DeadlineSeconds != nil {
		l.Deadline = time.Duration(*d.DeadlineSeconds * float64(time.Second))
	}
	if d.AllowsPerHour != nil {
		l.AllowsPerHour = *d.AllowsPerHour
	}
	if d.ServerAllowsPerHour != nil {
		l.ServerAllowsPerHour = *d.ServerAllowsPerHour
	}
	return l
}

// DelegatedRule delegates some kinds of request to one agent seat, or to a
// panel of two that must both allow.
type DelegatedRule struct {
	Kinds []delegated.Kind `yaml:"kinds" json:"kinds" js:"required"`

	Delegates []string `yaml:"delegates" json:"delegates" js:"required" desc:"The agent seat that decides, or two for a panel that must both allow (any disagreement escalates); a panel's two run on different first llm entries. A delegate of server commands holds no SSH access, and a request a delegate made goes to people."`

	EscalateTo []string `yaml:"escalate_to" json:"escalate_to" js:"required" desc:"The people an escalation is put to, beside administrators: at least one. They read what was decided for them, and may approve what the rule's kinds ask as approvers do."`

	SampleOneIn int `yaml:"sample_one_in,omitempty" json:"sample_one_in,omitempty" desc:"One decision in this many is shown to the escalate_to people for a spot-check after the fact: 1 to 1000. Empty is 10."`

	AlwaysEscalatePaths []string `yaml:"always_escalate_paths,omitempty" json:"always_escalate_paths,omitempty" desc:"Repository path globs (docs/**, services/*/billing/**) a merge or deploy touching which goes to people, beside the built-in list: only for a rule of pr_merge or deploy. At most 64, each at most 128 bytes."`

	RequiredChecks []DelegatedRequiredChecks `yaml:"required_checks,omitempty" json:"required_checks,omitempty" desc:"Checks a repository's branch requires before a delegate's merge into it or deploy from it stands, beside any its code host requires there: each passes only as one that ran and succeeded on exactly the commit decided, reported by somebody the code host names who is not one of the company's agents. Only for a rule of pr_merge or deploy. At most 64 entries, one per repository and branch."`
}

// DelegatedRequiredChecks are the checks a rule requires on one repository's branch at the
// company's code host (delegated.RequiredChecks).
type DelegatedRequiredChecks struct {
	Repo string `yaml:"repo" json:"repo" js:"required" desc:"The repository at the company's code host, as owner/name."`

	Branch string `yaml:"branch" json:"branch" js:"required" desc:"The branch a merge targets, or a deploy's changes merged into, as the code host names it."`

	Checks []string `yaml:"checks" json:"checks" js:"required" desc:"The checks' names exactly as the code host shows them (on GitHub, a workflow job's name). At least one, at most 32, each at most 128 bytes."`
}

// Release is what the rule adds to a merge's or a deploy's conditions.
func (r DelegatedRule) Release() delegated.Release {
	out := delegated.Release{EscalatePaths: slices.Clone(r.AlwaysEscalatePaths)}
	for _, rc := range r.RequiredChecks {
		out.RequiredChecks = append(out.RequiredChecks, delegated.RequiredChecks{Repo: rc.Repo, Branch: rc.Branch,
			Checks: slices.Clone(rc.Checks)})
	}
	return out
}

// fieldDescriptions is the schema's description of the rule's kinds, which
// name a tool a `desc` tag cannot read from its constant.
func (DelegatedRule) fieldDescriptions() map[string]string {
	return map[string]string{
		"kinds": "The kinds of request this rule delegates: " + string(delegated.KindSSHOperate) +
			" (an agent's command on a server as its operate user), " + string(delegated.KindPRMerge) +
			" (merging a change at the head it was asked about, " + toolname.AskToMerge + ") and " +
			string(delegated.KindDeploy) + " (deploying a commit that holds merged changes, " +
			toolname.AskToDeploy + "). " + string(delegated.KindSpend) + ", " +
			string(delegated.KindPublicPost) + ", " + string(delegated.KindAccountAdmin) + " and " +
			string(delegated.KindOther) + " are never delegated.",
	}
}

// The bounds of the block.
const (
	delegatedMaxRules       = 16
	delegatedMaxEscalateTo  = 32
	delegatedMaxSampleOneIn = 1000
	// delegatedMaxDelegates is a panel: two seats on two models.
	delegatedMaxDelegates = 2
	// delegatedMaxPaths bounds a rule's own globs, the SSH list's bound: a
	// company's sensitive places are a handful of directories, not a tree.
	delegatedMaxPaths = 64
	// delegatedMaxRequiredChecks bounds a rule's required_checks entries at
	// the paths' bound: one per repository and branch a company releases
	// from, which is a handful of services.
	delegatedMaxRequiredChecks = 64
	// delegatedMaxCheckNameBytes is a declared check's longest name, a path
	// glob's bound: a workflow job's name with its matrix values is a few
	// dozen bytes.
	delegatedMaxCheckNameBytes = 128
)

// DelegatedSampleRange is the spot-check rate a rule may set in
// sample_one_in, lowest and highest, and the engine's default where it sets none.
func DelegatedSampleRange() (lowest, highest, fallback int) {
	return 1, delegatedMaxSampleOneIn, delegated.DefaultSampleOneIn
}

// SampleRate is one in how many of the rule's decisions are spot-checked.
func (r DelegatedRule) SampleRate() int {
	if r.SampleOneIn == 0 {
		return delegated.DefaultSampleOneIn
	}
	return r.SampleOneIn
}

// RuleFor is the rule that delegates kind, by its 1-based number, and false
// where delegation is off or no rule names kind.
func (d DelegatedDecisions) RuleFor(kind delegated.Kind) (DelegatedRule, int, bool) {
	if !d.Enabled || !kind.Delegable() {
		return DelegatedRule{}, 0, false
	}
	for i, r := range d.Rules {
		if slices.Contains(r.Kinds, kind) {
			return r, i + 1, true
		}
	}
	return DelegatedRule{}, 0, false
}

// DelegateSeats is every seat an enabled rule names a delegate, each once.
func (d DelegatedDecisions) DelegateSeats() []string {
	if !d.Enabled {
		return nil
	}
	var out []string
	for _, r := range d.Rules {
		for _, h := range r.Delegates {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// EscalationPeople is every person a rule names in escalate_to, each once,
// whether or not delegation is on: they read what delegates decided.
func (d DelegatedDecisions) EscalationPeople() []string {
	var out []string
	for _, r := range d.Rules {
		for _, h := range r.EscalateTo {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// SSHMayApprove is every person, beside administrators, who may approve an
// operate command: the approvers, then the people the ssh_operate rule puts an
// escalation to.
func (c *Company) SSHMayApprove() []string {
	if c == nil {
		return nil
	}
	var out []string
	if s := c.Integrations.SSH; s != nil {
		out = slices.Clone(s.Approvers)
	}
	for _, h := range c.DelegatedDecisions.EscalateFor(delegated.KindSSHOperate) {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// EscalateFor is the people the rule naming kind puts an escalation to,
// whether or not delegation is on: they may approve the kind's requests.
func (d DelegatedDecisions) EscalateFor(kind delegated.Kind) []string {
	for _, r := range d.Rules {
		if slices.Contains(r.Kinds, kind) {
			return slices.Clone(r.EscalateTo)
		}
	}
	return nil
}

// validateDelegatedDecisions holds every rule to delegable kinds each in one rule,
// agent delegates that cannot request what they decide (a panel's two on two
// models), and at least one person to escalate to.
//
// AT LEAST ONE PERSON, never "administrators will do": who administers the
// company is the identity directory's, which changes without a revision, so a
// check of it here would not hold after the write.
func (c *Company) validateDelegatedDecisions(o *org.Organization) error {
	d := c.DelegatedDecisions
	var p problems
	path := field("delegated_decisions")
	if n := len(d.Rules); n > delegatedMaxRules {
		p.addSaying(at(path, "rules"), ErrOutOfRange, fmt.Sprintf("A company has at most %d rules.",
			delegatedMaxRules), "%d rules is more than %d", n, delegatedMaxRules)
	}
	claimed := map[delegated.Kind]int{}
	for i, r := range d.Rules {
		here := idx(at(path, "rules"), i)
		if len(r.Kinds) == 0 {
			p.addSaying(at(here, "kinds"), ErrMissing, "Pick at least one kind of request.",
				"name the kinds this rule delegates: %s", words.Or(delegated.DelegableKinds()))
		}
		for j, k := range r.Kinds {
			switch prior, taken := claimed[k]; {
			case k != delegated.KindOther && slices.Contains(delegated.NeverDelegated(), k):
				p.addSaying(idx(at(here, "kinds"), j), ErrConflict,
					fmt.Sprintf("An administrator decides %s at a fresh sign-in, never a delegate.",
						kindSaid(k)),
					"%q is never delegated: an administrator answers each at a fresh step-up; give %s", k,
					words.Or(delegated.DelegableKinds()))
			case !k.Delegable():
				p.addSaying(idx(at(here, "kinds"), j), ErrUnknownValue,
					fmt.Sprintf("%q is not a kind of request a rule can decide.", k),
					"%q is not a kind a rule delegates; give %s", k, words.Or(delegated.DelegableKinds()))
			case taken:
				p.addSaying(idx(at(here, "kinds"), j), ErrConflict,
					fmt.Sprintf("Rule %d already decides %s. A kind of request is in one rule only.", prior,
						kindSaid(k)),
					"%s is already delegated by rule %d; a kind is in one rule", k, prior)
			default:
				claimed[k] = i + 1
			}
		}
		c.checkDelegates(&p, at(here, "delegates"), o, r)
		switch n := len(r.EscalateTo); {
		case n == 0:
			p.addSaying(at(here, "escalate_to"), ErrMissing, "Pick at least one person.",
				"name at least one person an escalation is put to; administrators are added to them")
		case n > delegatedMaxEscalateTo:
			p.addSaying(at(here, "escalate_to"), ErrOutOfRange, fmt.Sprintf("Pick at most %d people.",
				delegatedMaxEscalateTo), "%d people is more than %d", n, delegatedMaxEscalateTo)
		}
		seen := map[string]bool{}
		for j, handle := range r.EscalateTo {
			switch role := o.Role(handle); {
			case role == nil:
				p.addSaying(idx(at(here, "escalate_to"), j), ErrUnknownValue,
					fmt.Sprintf("@%s is not a seat in this company.", handle),
					"%q is not a person's seat; only people answer an escalation", handle)
			case !role.IsHuman():
				p.addSaying(idx(at(here, "escalate_to"), j), ErrUnknownValue,
					fmt.Sprintf("%s is an agent. Only people answer an escalation.", role.Name),
					"%q is not a person's seat; only people answer an escalation", handle)
			case seen[handle]:
				p.addSaying(idx(at(here, "escalate_to"), j), ErrConflict,
					fmt.Sprintf("%s is listed twice.", role.Name), "%q is listed twice", handle)
			}
			seen[handle] = true
		}
		if s := r.SampleOneIn; s < 0 || s > delegatedMaxSampleOneIn {
			p.addSaying(at(here, "sample_one_in"), ErrOutOfRange,
				fmt.Sprintf("From 1 to %d.", delegatedMaxSampleOneIn),
				"%d is outside 1 to %d; leave it empty for %d", s, delegatedMaxSampleOneIn,
				delegated.DefaultSampleOneIn)
		}
		checkRulePaths(&p, at(here, "always_escalate_paths"), r)
		checkRequiredChecks(&p, at(here, "required_checks"), r)
	}
	// ABSENT IS THE DEFAULT; anything written is held to its range.
	if v := d.DeadlineSeconds; v != nil {
		p.within(at(path, "deadline_seconds"), *v, delegatedDeadlineWhy)
	}
	if v := d.AllowsPerHour; v != nil {
		p.within(at(path, "allows_per_hour"), float64(*v), delegatedAllowsWhy)
	}
	if v := d.ServerAllowsPerHour; v != nil {
		p.within(at(path, "server_allows_per_hour"), float64(*v), delegatedAllowsWhy)
	}
	return p.err()
}

// Why each limit has the range it has, for the operator reading a refusal.
const (
	delegatedDeadlineWhy = "a delegate needs a few minutes to answer, and a request with its delegates " +
		"longer than a paused box is kept reaches people after the box was let go"
	delegatedAllowsWhy = "a delegate decides one request a turn, so more than one allow a minute " +
		"bounds nothing"
)

// checkDelegates holds a rule's delegates to one agent seat or a panel of two
// on different models, none of which can request a kind the rule delegates.
func (c *Company) checkDelegates(p *problems, path Path, o *org.Organization, r DelegatedRule) {
	switch n := len(r.Delegates); {
	case n == 0:
		p.addSaying(path, ErrMissing, "Pick the agent that decides.",
			"name the agent seat that decides, or two for a panel")
		return
	case n > delegatedMaxDelegates:
		p.addSaying(path, ErrOutOfRange, "Pick one agent, or two for a panel.",
			"%d delegates is more than a panel of %d", n, delegatedMaxDelegates)
		return
	}
	var seats []*org.Role
	for i, handle := range r.Delegates {
		here := idx(path, i)
		role := o.Role(handle)
		switch {
		case role == nil:
			p.addSaying(here, ErrUnknownValue, fmt.Sprintf("@%s is not a seat in this company.", handle),
				"%q is not a seat of this company", handle)
			continue
		case role.IsHuman():
			p.addSaying(here, ErrUnknownValue,
				fmt.Sprintf("%s is a person. An agent decides, and people get what it escalates.", role.Name),
				"%q is a person's seat; a delegate is an agent seat, and a person decides through escalate_to",
				handle)
			continue
		case slices.Contains(seats, role):
			p.addSaying(here, ErrConflict, "A panel is two different agents.",
				"%q is listed twice; a panel is two different seats", handle)
			continue
		}
		for _, k := range r.Kinds {
			if why := c.requests(handle, k); why != "" {
				p.addSaying(here, ErrConflict,
					fmt.Sprintf("%s can ask for %s itself, so it can't decide them.", role.Name, kindSaid(k)),
					"%q %s, so it cannot decide %s requests: a delegate never decides a kind it can request",
					handle, why, k)
			}
		}
		seats = append(seats, role)
	}
	if len(seats) == 2 {
		first, second := firstLLM(seats[0]), firstLLM(seats[1])
		if first == "" || second == "" || first == second {
			p.addSaying(path, ErrConflict,
				fmt.Sprintf("%s and %s run on the same model. A panel needs two different models.",
					seats[0].Name, seats[1].Name),
				"a panel's two delegates run on different models: give %s and %s different first llm entries",
				seats[0].Handle(), seats[1].Handle())
		}
	}
}

// requests is how handle can request kind, "" where it cannot.
func (c *Company) requests(handle string, kind delegated.Kind) string {
	if kind != delegated.KindSSHOperate {
		return ""
	}
	for role := range c.EachRole() {
		if role.IdentityKey() == handle && role.Integrations.SSH != nil {
			return "holds SSH access (roles[].integrations.ssh)"
		}
	}
	return ""
}

// firstLLM is the first providers.llm entry a seat's executor runs on, "" for
// a seat that names none.
func firstLLM(r *org.Role) string {
	if len(r.LLM) == 0 {
		return ""
	}
	return strings.TrimSpace(r.LLM[0])
}

// releases reports whether r delegates a merge or a deploy, the two kinds a
// rule's paths and checks are read for.
func (r DelegatedRule) releases() bool {
	return slices.Contains(r.Kinds, delegated.KindPRMerge) || slices.Contains(r.Kinds, delegated.KindDeploy)
}

// kindSaid is a kind of request as a person reads it in a refusal.
func kindSaid(k delegated.Kind) string {
	switch k {
	case delegated.KindSSHOperate:
		return "server commands"
	case delegated.KindPRMerge:
		return "merges"
	case delegated.KindDeploy:
		return "deploys"
	case delegated.KindSpend:
		return "payments and budgets"
	case delegated.KindPublicPost:
		return "public posts"
	case delegated.KindAccountAdmin:
		return "account administration changes"
	}
	return string(k)
}

// checkRulePaths holds a rule's own always-escalate globs to a rule that
// delegates a merge or a deploy, and each to a path glob a repository's paths
// are matched by (gitref.ParsePathGlob).
func checkRulePaths(p *problems, path Path, r DelegatedRule) {
	if len(r.AlwaysEscalatePaths) == 0 {
		return
	}
	if !r.releases() {
		p.addSaying(path, ErrConflict, "Paths apply only to merges and deploys.",
			"paths escalate a merge or a deploy; this rule delegates neither %s nor %s",
			delegated.KindPRMerge, delegated.KindDeploy)
		return
	}
	if n := len(r.AlwaysEscalatePaths); n > delegatedMaxPaths {
		p.addSaying(path, ErrOutOfRange, fmt.Sprintf("At most %d paths.", delegatedMaxPaths),
			"%d paths is more than %d", n, delegatedMaxPaths)
		return
	}
	for i, glob := range r.AlwaysEscalatePaths {
		if _, err := gitref.ParsePathGlob(glob); err != nil {
			p.addSaying(idx(path, i), ErrUnknownValue, fmt.Sprintf("%q is not a path pattern such as billing/**.",
				glob), "%q is not a path glob: %s", glob, err.Error())
		}
	}
}

// repositoryPart is one part of a repository's path: letters, digits, '.', '_' and '-', at
// most 100. One of dots and dashes alone is a step, or stands between a repository and its
// own pages.
var repositoryPart = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9._-]{0,99}[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)
})

// isRepository reports whether path can name a repository at a code host: an owner and a
// name, with more parts between them where the host has groups.
func isRepository(path string) bool {
	parts := strings.Split(path, "/")
	return len(parts) > 1 && ownerName().MatchString(strings.ToLower(parts[0])) &&
		!slices.ContainsFunc(parts, func(part string) bool { return len(part) > 100 || !repositoryPart().MatchString(part) })
}

// checkRequiredChecks holds a rule's required checks to a rule that delegates
// a merge or a deploy, each entry to one repository's branch once, and each
// check to a name a report can carry, once.
func checkRequiredChecks(p *problems, path Path, r DelegatedRule) {
	if len(r.RequiredChecks) == 0 {
		return
	}
	if !r.releases() {
		p.addSaying(path, ErrConflict, "Required checks apply only to merges and deploys.",
			"required checks hold a merge or a deploy; this rule delegates neither %s nor %s",
			delegated.KindPRMerge, delegated.KindDeploy)
		return
	}
	if n := len(r.RequiredChecks); n > delegatedMaxRequiredChecks {
		p.addSaying(path, ErrOutOfRange, fmt.Sprintf("At most %d repositories.", delegatedMaxRequiredChecks),
			"%d entries is more than %d", n, delegatedMaxRequiredChecks)
		return
	}
	targets := map[string]int{}
	for i, rc := range r.RequiredChecks {
		here := idx(path, i)
		if !isRepository(rc.Repo) {
			p.addSaying(at(here, "repo"), ErrShape,
				fmt.Sprintf("%q is not a repository. Write it as owner/name, like acme/api.", rc.Repo),
				"%q is not a repository; give it as owner/name, such as acme/api", rc.Repo)
		}
		if !gitref.ValidBranch(rc.Branch) {
			p.addSaying(at(here, "branch"), ErrShape, fmt.Sprintf("%q is not a branch name.", rc.Branch),
				"%q is not a branch name; give the branch as the code host names it, such as main", rc.Branch)
		}
		target := strings.ToLower(rc.Repo) + "\x00" + rc.Branch
		if was, dup := targets[target]; dup {
			p.addSaying(here, ErrConflict, fmt.Sprintf("%s %s is listed twice. Put its checks in one entry.",
				rc.Repo, rc.Branch), "%s's %s is listed twice (first at required_checks[%d]); give its checks "+
				"in one entry", rc.Repo, rc.Branch, was)
		} else {
			targets[target] = i
		}
		checkCheckNames(p, at(here, "checks"), rc.Checks)
	}
}

// checkCheckNames holds one entry's checks to at least one and at most a
// merge gate's bound, each a name a report can carry, once.
func checkCheckNames(p *problems, path Path, checks []string) {
	switch n := len(checks); {
	case n == 0:
		p.addSaying(path, ErrMissing, "Add at least one check.",
			"name at least one check, as the code host shows it")
		return
	case n > CodeMaxRequiredChecks:
		p.addSaying(path, ErrOutOfRange, fmt.Sprintf("At most %d checks on one branch.", CodeMaxRequiredChecks),
			"%d checks is more than the %d one branch may require", n, CodeMaxRequiredChecks)
		return
	}
	named := map[string]int{}
	for i, name := range checks {
		switch was, dup := named[name]; {
		case strings.TrimSpace(name) == "":
			p.addSaying(idx(path, i), ErrMissing, "A check needs a name.", "a check has a name")
		case strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl):
			p.addSaying(idx(path, i), ErrShape,
				fmt.Sprintf("%q has spaces at its ends. A check's name is matched exactly.", name),
				"%q has spaces at its ends or a control character; a check's name is matched exactly", name)
		case len(name) > delegatedMaxCheckNameBytes:
			p.addSaying(idx(path, i), ErrOutOfRange,
				fmt.Sprintf("A check's name is at most %d bytes.", delegatedMaxCheckNameBytes),
				"a check's name is at most %d bytes", delegatedMaxCheckNameBytes)
		case dup:
			p.addSaying(idx(path, i), ErrConflict, fmt.Sprintf("%q is listed twice.", name),
				"%q is listed twice (first at checks[%d])", name, was)
		default:
			named[name] = i
		}
	}
}

// The words of [Company.delegatedAdvisories], each warning's Item the
// repository: no code host at all, and a repository outside what the company has there.
var (
	checksWithoutHostAdvice = says("Required checks without a code host",
		"A decision rule requires checks on this repository, but the company has no code host connected, so "+
			"they are never read. Connect one or remove the checks.")
	checksOutsideAdvice = says("Required checks outside your code",
		"This repository is outside the accounts the company names at its code host, so its required "+
			"checks are never read. Name its owner there or remove the checks.")
)

// delegatedAdvisories says where a rule requires checks of a repository that is not the
// company's at any code host it has, as far as this node can tell: no merge or deploy is
// asked there, so the entry is never read.
func (c *Company) delegatedAdvisories() []Warning {
	var out []Warning
	owners, known := c.writtenOwners()
	if !known {
		return nil
	}
	hosted := c.HasCodeHost()
	for i, r := range c.DelegatedDecisions.Rules {
		for j, rc := range r.RequiredChecks {
			here := idx(at(idx(at(field("delegated_decisions"), "rules"), i), "required_checks"), j)
			var w Warning
			switch {
			case !hosted:
				w = checksWithoutHostAdvice.raise(at(here, "repo"), fmt.Sprintf("the company has no code host "+
					"connected, so the checks required of %s are never read", rc.Repo))
			case !(codehost.Repository{Path: rc.Repo}).Under(owners):
				w = checksOutsideAdvice.raise(at(here, "repo"), fmt.Sprintf("%s is not under an owner the "+
					"company names at its code host (%s), so no merge or deploy there is asked and its checks are "+
					"never read; name its owner there, for GitHub in integrations.github.provisioning.org or a "+
					"seat's integrations.github.repos", rc.Repo, words.And(owners)))
			default:
				continue
			}
			w.Item = rc.Repo
			out = append(out, w)
		}
	}
	return out
}

// namesGitHubOwners reports whether every owner the GitHub configuration names is written
// out, and none given as a ${VAR} reference.
func (c *Company) namesGitHubOwners() bool {
	gh := c.Integrations.GitHub
	if gh == nil {
		return false
	}
	var named []string
	if pv := gh.Provisioning; pv != nil {
		named = append(append(named, pv.Org), pv.Repos...)
	}
	for role := range c.EachRole() {
		if rg := role.Integrations.GitHub; rg != nil {
			named = append(named, rg.Repos...)
		}
	}
	return !slices.ContainsFunc(named, envref.Has)
}
