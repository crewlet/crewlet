// The company's settings that are not numbers, as the engine applies them.

package queries

import (
	"context"

	"github.com/crewlet/crewlet/internal/config"
)

// SettingGroup is which screen changes a setting in place.
type SettingGroup string

// The groups.
const (
	// SettingCompany is the company's own: its clock.
	SettingCompany SettingGroup = "company"
	// SettingCode is Gitlet's: the domain its commits are addressed in.
	SettingCode SettingGroup = "code"
	// SettingKnowledge is the knowledge base's: where its pages live and
	// how it is searched.
	SettingKnowledge SettingGroup = "knowledge"
	// SettingTracker is the tracker's: where the company keeps its work.
	SettingTracker SettingGroup = "tracker"
	// SettingChat is the chat's: where the company talks.
	SettingChat SettingGroup = "chat"
	// SettingSignIn is the company's sign-in policy, answered on
	// `sign_in_policy`.
	SettingSignIn SettingGroup = "sign_in"
	// SettingAdvisor is the Advisor's: what its model may do with nobody asked.
	SettingAdvisor SettingGroup = "advisor"
)

// SettingGroups are every group.
var SettingGroups = []SettingGroup{SettingCompany, SettingCode, SettingKnowledge, SettingTracker, SettingChat, SettingSignIn, SettingAdvisor}

// SettingKind is what a setting's value is, and so how a screen types it.
type SettingKind string

// The kinds.
const (
	// SettingText is a line of text: a domain name.
	SettingText SettingKind = "text"
	// SettingZone is an IANA time zone.
	SettingZone SettingKind = "zone"
	// SettingContainer is one container key: a space.
	SettingContainer SettingKind = "container"
	// SettingContainers is a list of container keys.
	SettingContainers SettingKind = "containers"
	// SettingSwitch is on or off.
	SettingSwitch SettingKind = "switch"
	// SettingChoice is one of the row's Choices.
	SettingChoice SettingKind = "choice"
)

// SettingKinds are every kind.
var SettingKinds = []SettingKind{SettingText, SettingZone, SettingContainer, SettingContainers, SettingSwitch, SettingChoice}

// SettingRow is one setting of the company document that is not a number:
// where the document sets it, the value the engine applies, and the engine's
// default for it. [LimitRow] is its numeric sibling.
//
// THE VALUE IS THE APPLIED ONE, its default applied, for [LimitRow]'s reason:
// a screen's own copy of `HOME` or UTC would drift from the engine.
//
// SET IS KNOWABLE HERE, unlike on a limit: each is a pointer or an
// empty-is-unset field; a document writing the default value says Set.
//
// The validator holds each value ([config.Fault.Said]): no rule is copied
// onto the row.
type SettingRow struct {
	// Key is the setting's path in the company document, as `PATCH /config`
	// names it.
	Key   string       `json:"key"`
	Group SettingGroup `json:"group"`
	Kind  SettingKind  `json:"kind"`
	// Value is what the engine applies: a string for text, a zone or a
	// container, a list of strings for containers, a bool for a switch.
	Value any `json:"value"`
	// Default is what it applies where the document writes nothing.
	Default any `json:"default"`
	// Set is whether the company document writes Key.
	Set bool `json:"set"`
	// Off is whether Value switches the setting off: an empty skills
	// container is no tool skills.
	Off bool `json:"off"`
	// HasOff is whether the setting has an Off of its own, an empty value
	// that is a setting distinct from the default (`skills_container: ""`),
	// so a screen offers it exactly where this is true.
	HasOff bool `json:"has_off"`
	// Choices is each value a choice can have in this company, in the order a
	// screen lists them, and absent for every other kind.
	Choices []ChoiceOption `json:"choices,omitempty"`
}

// ChoiceOption is one value of a choice.
type ChoiceOption struct {
	Value string `json:"value"`
	// Title is what a person calls it.
	Title string `json:"title"`
}

// SettingsAnswer is what `settings` answers.
type SettingsAnswer struct {
	Settings []SettingRow `json:"settings"`
}

// setting declares one row: whether it applies to a company, and how to read
// it off one.
type setting struct {
	key     string
	group   SettingGroup
	kind    SettingKind
	hasOff  bool
	applies func(*config.Company) bool
	// read is the applied value and whether the document writes the key.
	read func(*config.Company) (value any, set bool)
	// unset removes the key from a copy of a company, which read then
	// answers the default of.
	unset func(*config.Company)
	// choices is each value there is, for a choice.
	choices func(*config.Company) []ChoiceOption
}

// always applies a setting to every company.
func always(*config.Company) bool { return true }

// hostsCode applies a setting to a company Gitlet hosts code for: the
// validator refuses a code setting on any other.
func hostsCode(c *config.Company) bool { return c.Code.Backend == config.CodeGitlet }

// hasKnowledge applies a setting to a company that runs a knowledge base.
func hasKnowledge(c *config.Company) bool {
	return c.KnowledgeBackendFor() != config.KnowledgeNone
}

// settings is every row the answer reports, in the order a screen draws them.
//
// ONE TABLE, each row read through one getter for both the applied company
// and its default, so a row's value and its default can never be read from
// two different fields ([limits] says the same of the numbers).
var settings = []setting{
	{key: "timezone", group: SettingCompany, kind: SettingZone, applies: always,
		read: func(c *config.Company) (any, bool) {
			return c.Location().String(), c.Timezone != ""
		},
		unset: func(c *config.Company) { c.Timezone = "" }},
	// WHATEVER MODEL THE ADVISOR HAS, or none yet: what it may do is decided
	// before it can do anything.
	{key: "advisor.acts_alone", group: SettingAdvisor, kind: SettingSwitch, applies: always,
		read: func(c *config.Company) (any, bool) {
			return c.Advisor.MayActAlone(), c.Advisor.ActsAlone != nil
		},
		unset: func(c *config.Company) { c.Advisor.ActsAlone = nil }},
	{key: "tracker.backend", group: SettingTracker, kind: SettingChoice, applies: always,
		read: func(c *config.Company) (any, bool) {
			return string(c.TrackerBackendFor()), c.Tracker.Backend != ""
		},
		unset:   func(c *config.Company) { c.Tracker.Backend = "" },
		choices: func(c *config.Company) []ChoiceOption { return choicesOf(c.TrackerChoices()) }},
	{key: "chat.backend", group: SettingChat, kind: SettingChoice, applies: always,
		read: func(c *config.Company) (any, bool) {
			return string(c.ChatBackendFor()), c.Chat.Backend != ""
		},
		unset:   func(c *config.Company) { c.Chat.Backend = "" },
		choices: func(c *config.Company) []ChoiceOption { return choicesOf(c.ChatChoices()) }},
	{key: "code.identity_domain", group: SettingCode, kind: SettingText, applies: hostsCode,
		read: func(c *config.Company) (any, bool) {
			return c.Code.IdentityDomainResolved(), c.Code.IdentityDomain != ""
		},
		unset: func(c *config.Company) { c.Code.IdentityDomain = "" }},
	{key: "knowledge.backend", group: SettingKnowledge, kind: SettingChoice, applies: always,
		read: func(c *config.Company) (any, bool) {
			return string(c.KnowledgeBackendFor()), c.Knowledge.Backend != ""
		},
		unset:   func(c *config.Company) { c.Knowledge.Backend = "" },
		choices: func(c *config.Company) []ChoiceOption { return choicesOf(c.KnowledgeChoices()) }},
	{key: "knowledge.root_space", group: SettingKnowledge, kind: SettingContainer,
		hasOff: true, applies: hasKnowledge,
		read: func(c *config.Company) (any, bool) {
			return c.RootSpaceKey(), c.Knowledge.RootSpace != nil
		},
		unset: func(c *config.Company) { c.Knowledge.RootSpace = nil }},
	{key: "knowledge.skills_container", group: SettingKnowledge, kind: SettingContainer,
		hasOff: true, applies: hasKnowledge,
		read: func(c *config.Company) (any, bool) {
			return c.SkillsContainerKey(), c.Knowledge.SkillsContainer != nil
		},
		unset: func(c *config.Company) { c.Knowledge.SkillsContainer = nil }},
	// EMPTY IS EVERY SPACE, the default, never Off: an unscoped search.
	{key: "knowledge.scope", group: SettingKnowledge, kind: SettingContainers, applies: hasKnowledge,
		read: func(c *config.Company) (any, bool) {
			scope := append([]string{}, c.Knowledge.KnowledgeScope...)
			return scope, len(scope) > 0
		},
		unset: func(c *config.Company) { c.Knowledge.KnowledgeScope = nil }},
}

func choicesOf(apps []config.VendorApp) []ChoiceOption {
	out := make([]ChoiceOption, len(apps))
	for i, app := range apps {
		out[i] = ChoiceOption{Value: app.Name, Title: app.Title}
	}
	return out
}

// settingsAnswer is every row that applies to c, beside its defaults.
func settingsAnswer(c *config.Company) SettingsAnswer {
	out := make([]SettingRow, 0, len(settings))
	for _, s := range settings {
		if !s.applies(c) {
			continue
		}
		value, set := s.read(c)
		// A COPY WITH THE KEY UNWRITTEN, so a default the engine derives
		// from the rest of the document is derived from this company's.
		// Shallow is enough: each unset assigns a field of a value struct,
		// never through a pointer.
		d := *c
		s.unset(&d)
		def, _ := s.read(&d)
		var choices []ChoiceOption
		if s.choices != nil {
			choices = s.choices(c)
		}
		out = append(out, SettingRow{
			Key: s.key, Group: s.group, Kind: s.kind,
			Value: value, Default: def, Set: set,
			Off:    s.hasOff && value == "",
			HasOff: s.hasOff, Choices: choices,
		})
	}
	return SettingsAnswer{Settings: out}
}

// companySettings answers the settings of the company this node runs, and
// none on a node running no company.
func (s Sources) companySettings(context.Context, Params) (any, error) {
	company, _ := s.Company()
	if company == nil {
		return SettingsAnswer{Settings: []SettingRow{}}, nil
	}
	return settingsAnswer(company), nil
}
