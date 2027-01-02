package executor

import (
	"encoding/json"
	"regexp"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/jsonobject"
)

// openCodeToday is text, a settings file at at, as the box's OpenCode has it in config.get's answer, as far as a launch
// judges that ([openCodeTaken]): each setting under the name it has today, those of an older release's names before
// today's, and what OpenCode can't read dropped alone (measured, 2.3.2 and 2.7.0 alike:
// testdata/opencode/2.7.0/settings/today.json). LEFT OUT IS WHAT NO LAUNCH JUDGES SO: a tool OpenCode has renamed keeps
// its old name here, its servers are [openCodeOverrules]', and of an agent it drops whole for one bad field the rest is read.
func openCodeToday(at, text string) openCodePolicyDoc {
	file := claudesettings.Members(json.RawMessage(text))
	doc := openCodePolicyDoc{Type: "document", Path: at}
	info := &doc.Info
	info.Permissions = slices.Concat(openCodeSwitched(file["tools"]), openCodeByTool(file["permission"]),
		openCodeRulesIn(file["permissions"], openCodePermits))
	info.Policies = slices.Concat(openCodeProviderRules(file["enabled_providers"], file["disabled_providers"]),
		openCodeRulesIn(claudesettings.Members(file["experimental"])["policies"], openCodeAllows),
		openCodeRulesIn(file["policies"], openCodeAllows))
	info.Plugins = openCodePluginsIn(file["plugin"], file["plugins"])
	from := claudesettings.Members(file["skills"]) // an older release's
	for _, list := range []json.RawMessage{file["skills"], from["paths"], from["urls"]} {
		info.Skills = append(info.Skills, openCodeTexts(openCodeItems(list))...)
	}
	for _, under := range []string{"agent", "mode", "agents"} { // the later whole over the earlier
		said := claudesettings.Members(claudesettings.Members(file[under])[openCodeAgent])
		if said == nil {
			continue
		}
		agent := openCodePolicyAgent{Disabled: openCodeSwitch(said["disabled"]),
			Permissions: openCodeRulesIn(said["permissions"], openCodePermits)}
		if under != "agents" {
			agent.Disabled = openCodeSwitch(said["disable"])
			agent.Permissions = openCodeLastByTool(openCodeSwitched(said["tools"]), openCodeByTool(said["permission"]))
		}
		info.Agents = map[string]openCodePolicyAgent{openCodeAgent: agent}
	}
	return doc
}

// openCodeMovesToday is what of text, a settings file, moves where OpenCode compacts ([openCodeMovesPoint]), as config.get
// has it: what no release takes for a buffer moves nothing, and an older release's name counts where today's has none.
func openCodeMovesToday(text string) map[string]json.RawMessage {
	said := claudesettings.Members(claudesettings.Members(json.RawMessage(text))["compaction"])
	compaction := map[string]json.RawMessage{}
	if openCodeSwitch(said["auto"]) != nil {
		compaction["auto"] = said["auto"]
	}
	for _, buffer := range []json.RawMessage{said["buffer"], said["reserved"]} {
		if openCodeIsBuffer(buffer) {
			compaction["buffer"] = buffer
			break
		}
	}
	moves := map[string]json.RawMessage{}
	moves["compaction"], _ = json.Marshal(compaction) // as the plugins, all of it read as JSON
	moves["plugins"], _ = json.Marshal(openCodeToday("", text).Info.Plugins)
	return moves
}

// openCodeShareOf matches a share of a model's window as OpenCode takes one (packages/schema/src/config/compaction.ts).
var openCodeShareOf = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[1-9][0-9]?(\.[0-9]+)?%$`) })

// openCodeIsBuffer reports whether OpenCode takes raw for what it keeps free of a window: a number of tokens, or a share.
func openCodeIsBuffer(raw json.RawMessage) bool {
	if share, is := openCodeTextOf(raw); is {
		return openCodeShareOf().MatchString(share)
	}
	var tokens *int64
	return json.Unmarshal(raw, &tokens) == nil && tokens != nil && *tokens >= 0
}

// openCodePluginsIn is the plugins a file names, old its `plugin`, each a name or a list of one and its options, before
// those of its `plugins`, each a name or an object of both.
func openCodePluginsIn(old, today json.RawMessage) []json.RawMessage {
	var plugins []json.RawMessage
	for _, item := range openCodeItems(old) {
		if with := openCodeItems(item); len(with) == 2 {
			item, _ = json.Marshal(map[string]json.RawMessage{"package": with[0], "options": with[1]}) // each was read as JSON
		} else if _, named := openCodeTextOf(item); !named {
			continue
		}
		plugins = append(plugins, item)
	}
	return slices.DeleteFunc(append(plugins, openCodeItems(today)...), func(item json.RawMessage) bool {
		if _, named := openCodeTextOf(item); named {
			return false
		}
		with := claudesettings.Members(item)
		_, named := openCodeTextOf(with["package"])
		options, stated := with["options"]
		return !named || stated && claudesettings.Members(options) == nil
	})
}

// The effects a rule may have, openCodePermits of a permission and openCodeAllows of a policy. OpenCode drops a rule of
// any other, as one without an action or a resource.
var (
	openCodePermits = []string{"allow", "ask", "deny"}
	openCodeAllows  = []string{"allow", "deny"}
)

// openCodeRulesIn is each rule of list whose effect is one of effects.
func openCodeRulesIn(list json.RawMessage, effects []string) []openCodePolicyRule {
	var rules []openCodePolicyRule
	for _, item := range openCodeItems(list) {
		said := claudesettings.Members(item)
		action, acts := openCodeTextOf(said["action"])
		resource, on := openCodeTextOf(said["resource"])
		if effect, _ := openCodeTextOf(said["effect"]); acts && on && slices.Contains(effects, effect) {
			rules = append(rules, openCodePolicyRule{Action: action, Resource: resource, Effect: effect})
		}
	}
	return rules
}

// openCodeProviderRules is the policies that an older release's lists of providers are today: those enabled leave none but
// them, so that an empty list leaves none at all, and one that names nothing OpenCode can read says nothing.
func openCodeProviderRules(enabled, disabled json.RawMessage) []openCodePolicyRule {
	var rules []openCodePolicyRule
	rule := func(provider, effect string) {
		rules = append(rules, openCodePolicyRule{Action: "provider.use", Resource: openCodeProviderNow(provider), Effect: effect})
	}
	if only := openCodeItems(enabled); only != nil && (len(only) == 0 || len(openCodeTexts(only)) > 0) {
		rule("*", "deny")
		for _, provider := range openCodeTexts(only) {
			rule(provider, "allow")
		}
	}
	for _, provider := range openCodeTexts(openCodeItems(disabled)) {
		rule(provider, "deny")
	}
	return rules
}

// openCodeProviderNow is the name OpenCode has today for the provider an older release's setting calls name.
func openCodeProviderNow(name string) string {
	switch name {
	case "azure-cognitive-services":
		return "azure"
	case "google-vertex-anthropic":
		return "google-vertex"
	}
	return name
}

// openCodeSwitched is the rules of `tools`, each a tool switched on or off, in their order.
func openCodeSwitched(tools json.RawMessage) []openCodePolicyRule {
	var rules []openCodePolicyRule
	members, _ := jsonobject.Members(tools) // none of what is no object
	for _, tool := range members {
		if on := openCodeSwitch(tool.Value); on != nil {
			effect := map[bool]string{true: "allow", false: "deny"}[*on]
			rules = append(rules, openCodePolicyRule{Action: tool.Key, Resource: "*", Effect: effect})
		}
	}
	return rules
}

// openCodeByTool is the rules of `permission`, in their order: a word for every tool, or for each tool a word, or one for
// each pattern of what it is called with.
func openCodeByTool(permission json.RawMessage) []openCodePolicyRule {
	var rules []openCodePolicyRule
	rule := func(tool, resource string, said json.RawMessage) bool {
		effect, word := openCodeTextOf(said)
		if slices.Contains(openCodePermits, effect) {
			rules = append(rules, openCodePolicyRule{Action: tool, Resource: resource, Effect: effect})
		}
		return word
	}
	if rule("*", "*", permission) {
		return rules
	}
	tools, _ := jsonobject.Members(permission)
	for _, tool := range tools {
		if !rule(tool.Key, "*", tool.Value) {
			patterns, _ := jsonobject.Members(tool.Value)
			for _, pattern := range patterns {
				rule(tool.Key, pattern.Key, pattern.Value)
			}
		}
	}
	return rules
}

// openCodeLastByTool is an agent's rules by its older names: those of permission, and of switched, its `tools`, for each tool
// permission says nothing of. A tool both name stands where switched has it.
func openCodeLastByTool(switched, permission []openCodePolicyRule) []openCodePolicyRule {
	of := func(tool string, rules []openCodePolicyRule) []openCodePolicyRule {
		return slices.DeleteFunc(slices.Clone(rules), func(r openCodePolicyRule) bool { return r.Action != tool })
	}
	var rules []openCodePolicyRule
	for _, r := range switched {
		if over := of(r.Action, permission); len(over) > 0 {
			rules = append(rules, over...)
		} else {
			rules = append(rules, r)
		}
	}
	for _, r := range permission {
		if len(of(r.Action, switched)) == 0 {
			rules = append(rules, r)
		}
	}
	return rules
}

// openCodeItems is the items of raw where it is a list, and nil where it is none.
func openCodeItems(raw json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	return items
}

// openCodeTextOf is raw where it is a text.
func openCodeTextOf(raw json.RawMessage) (text string, is bool) {
	is = len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &text) == nil
	return text, is
}

// openCodeTexts is those of items that are texts.
func openCodeTexts(items []json.RawMessage) []string {
	var texts []string
	for _, item := range items {
		if text, is := openCodeTextOf(item); is {
			texts = append(texts, text)
		}
	}
	return texts
}

// openCodeSwitch is raw where it is a switch, and nil where it is none.
func openCodeSwitch(raw json.RawMessage) *bool {
	var on *bool
	if json.Unmarshal(raw, &on) != nil {
		return nil
	}
	return on
}
