package executor

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A CONFIGURATION'S POLICY MAY NOT TAKE WHAT A RUN WORKS BY UNSEEN. OpenCode loads no
// plugin, lists no skill, starts no MCP server, allows no tool's call and has no model of a
// provider that a `policies` entry ({action, resource, effect}) of a configuration document
// denies (`plugin.use`, `skill.use`, `mcp.use`, `tool.use`, `provider.use`, or
// `integration.use` on `<kind>:<target>`), and names no policy: the home's, a repository's
// `.opencode/` or root opencode.json, an OPENCODE_CONFIG_DIR's, and (read in its code,
// root's to write) /etc/opencode's (measured). Its rule, read from its code: the documents
// reversed, their policies flattened, the last matching rule deciding, so an earlier
// document's beats a later one's (measured both ways). The launch asks the box's OpenCode
// for those documents ([openCodeAsked]) and refuses a run whose own they deny, or whose seat
// skill they deny its agent the `skill` permission for ([openCodePolicy]).

// openCodePolicyDoc is one entry of `opencode api config.get`'s answer. A
// document's `permission` and `agent.<name>.permission` come as
// `permissions` and `agents.<name>.permissions` rules (measured on 2.3.2).
type openCodePolicyDoc struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Info struct {
		Policies    []openCodePolicyRule           `json:"policies"`
		Plugins     []json.RawMessage              `json:"plugins"`
		Skills      []string                       `json:"skills"`
		Permissions []openCodePolicyRule           `json:"permissions"`
		Agents      map[string]openCodePolicyAgent `json:"agents"`
		MCP         struct {
			Servers map[string]struct {
				Disabled *bool `json:"disabled"`
			} `json:"servers"`
		} `json:"mcp"`
	} `json:"info"`
}

// openCodePolicyAgent is what such a document says of one agent.
type openCodePolicyAgent struct {
	Disabled    *bool                `json:"disabled"`
	Permissions []openCodePolicyRule `json:"permissions"`
}

// openCodePolicyRule is one `policies` or permission entry, with the document
// and the key it is in.
type openCodePolicyRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
	doc, key string
}

// openCodePermissionDenies is the rule that decides the run's agent's
// permission for action on target where it denies it; false where none does.
// The order is OpenCode's own, as it lists the agent's rules (measured on
// 2.3.2): every document's `permission`, then the run's
// (top), then every document's `agent.build.permission`, then the run's
// agent's, the last rule whose action and resource glob match deciding.
func openCodePermissionDenies(docs []openCodePolicyDoc, top, agent []openCodePolicyRule, action,
	target string) (openCodePolicyRule, bool) {
	var rules []openCodePolicyRule
	for _, d := range docs {
		for _, r := range d.Info.Permissions {
			r.doc, r.key = d.Path, "permission"
			rules = append(rules, r)
		}
	}
	rules = append(rules, top...)
	for _, d := range docs {
		for _, r := range d.Info.Agents[openCodeAgent].Permissions {
			r.doc, r.key = d.Path, "agent."+openCodeAgent+".permission"
			rules = append(rules, r)
		}
	}
	rules = append(rules, agent...)
	for _, r := range slices.Backward(rules) {
		if openCodeGlob(r.Action).MatchString(action) && openCodeGlob(r.Resource).MatchString(target) {
			return r, r.Effect == "deny"
		}
	}
	return openCodePolicyRule{}, false
}

// openCodePersonsRules is every rule of docs' own top-level `permission` and
// `permissions` (config.get reports both as one list, ranked alike), in their
// order, an `ask` as `allow`: the run lays them after its own `*` allow, so a
// person's deny still decides and what would ask a person a headless run
// cannot answer is allowed (measured on 2.3.2: a home's, a repository's and an
// OPENCODE_CONFIG_DIR's deny, either form, a pattern's, and a narrower ask
// after a deny, which a copy of the deny alone would deny).
func openCodePersonsRules(docs []openCodePolicyDoc) []openCodePolicyRule {
	var rules []openCodePolicyRule
	for _, d := range docs {
		if d.Type != "document" {
			continue
		}
		for _, r := range d.Info.Permissions {
			if r.Effect == "ask" {
				r.Effect = "allow"
			}
			r.doc, r.key = d.Path, "permission"
			rules = append(rules, r)
		}
	}
	return rules
}

// openCodeRulesOver is what a run states for every agent over docs.
//
// ALLOW, STATED RATHER THAN INHERITED, in 2.0's ordered rule list: `opencode run` is
// headless, so a gate left at `ask` refuses the call and the run carries on without it. The
// box is the boundary, as for claude-code's bypassPermissions ([ClaudeCode.Script]), and a
// vendor default moves between releases. The person's own top-level rules follow it, an ask
// as allow, so their deny still decides ([openCodePersonsRules]). `question` alone is
// denied: it asks a PERSON through a form a headless run cancels, where the bridge's
// `ask_and_wait` parks the run on an answer. An agent's own rules are read after these (2.3.2).
func openCodeRulesOver(docs []openCodePolicyDoc) []openCodePolicyRule {
	return slices.Concat(openCodeRunRules("permissions", map[string]string{"action": "*", "resource": "*", "effect": "allow"}),
		openCodePersonsRules(docs),
		openCodeRunRules("permissions", map[string]string{"action": "question", "resource": "*", "effect": "deny"}))
}

// openCodeRunRules is rules as the run's own, under key, and
// openCodeRuleList them as its configuration writes them.
func openCodeRunRules(key string, rules ...map[string]string) []openCodePolicyRule {
	out := make([]openCodePolicyRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, openCodePolicyRule{Action: r["action"], Resource: r["resource"], Effect: r["effect"],
			doc: "the run's configuration", key: key})
	}
	return out
}

func openCodeRuleList(rules []openCodePolicyRule) []map[string]string {
	out := make([]map[string]string, 0, len(rules))
	for _, r := range rules {
		out = append(out, map[string]string{"action": r.Action, "resource": r.Resource, "effect": r.Effect})
	}
	return out
}

// openCodePluginIDs is each of the run's plugins' id, by its directory's
// name, read off the plugin's own source (opencode_steer.js,
// opencode_skills.js, opencode_toolenv.js, opencode_checkouts.js,
// opencode_count.js, opencode_over.js, opencode_sessions.js) so the two cannot
// disagree. BUILT AT FIRST USE: scanning six of them cost every push's hook about
// 76 KB at init under the race detector (cmd/crewlet's hook init bound).
var openCodePluginIDs = sync.OnceValue(func() map[string]string {
	return map[string]string{
		path.Base(Paths{}.OpenCodeSteerPlugin()):     openCodePluginID(openCodeSteerPlugin),
		path.Base(Paths{}.OpenCodeSkillsPlugin()):    openCodePluginID(openCodeSkillsPlugin),
		path.Base(Paths{}.OpenCodeToolEnvPlugin()):   openCodePluginID(openCodeToolEnvPlugin),
		path.Base(Paths{}.OpenCodeCheckoutsPlugin()): openCodePluginID(openCodeCheckoutsPlugin),
		path.Base(Paths{}.OpenCodeCountPlugin()):     openCodePluginID(openCodeCountPlugin),
		path.Base(Paths{}.OpenCodeOverPlugin()):      openCodePluginID(openCodeOverPlugin),
		path.Base(Paths{}.OpenCodeSessionsPlugin()):  openCodePluginID(openCodeSessionsPlugin),
	}
})

// openCodePluginIDLine is a plugin source's own `id: "<id>",` line.
var openCodePluginIDLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^\s*id:\s*"([^"]+)",?\s*$`)
})

// openCodePluginID is the id a plugin's source declares, "" unless it
// declares exactly one.
func openCodePluginID(src []byte) string {
	if m := openCodePluginIDLine().FindAllSubmatch(src, -1); len(m) == 1 {
		return string(m[0][1])
	}
	return ""
}

// openCodeIDMatches is whether a `plugins` entry's pattern names the plugin
// id as OpenCode matches one: the id, `*`, or `<prefix>.*` that the id starts
// with (measured on 2.3.2 and 2.4.1: `-crewlet.toolenv`, `-crewlet.*` and
// `-*` removed crewlet.toolenv; its path, `file://` or `/index.js` forms,
// `crewlet*`, `*.toolenv`, `crewlet.toolenv.*`, another case and an object's
// `package` removed nothing).
func openCodeIDMatches(pattern, id string) bool {
	prefix, glob := strings.CutSuffix(pattern, ".*")
	return pattern == id || pattern == "*" || (glob && strings.HasPrefix(id, prefix+"."))
}

// openCodeUseActions is what an `integration.use` rule on `<kind>:<target>`
// is read as (measured for each on 2.3.2).
var openCodeUseActions = map[string]string{"mcp": "mcp.use", "skill": "skill.use", "plugin": "plugin.use"}

// openCodePolicyDenies is the rule of docs, `config.get`'s answer, that
// decides action on target where it denies it; false where none does.
func openCodePolicyDenies(docs []openCodePolicyDoc, action, target string) (openCodePolicyRule, bool) {
	var rules []openCodePolicyRule
	for _, d := range slices.Backward(docs) {
		if d.Type != "document" {
			continue
		}
		for _, r := range d.Info.Policies {
			if r.Action == "integration.use" {
				if kind, rest, ok := strings.Cut(r.Resource, ":"); ok && openCodeUseActions[kind] != "" {
					r.Action, r.Resource = openCodeUseActions[kind], rest
				}
			}
			r.doc = d.Path
			rules = append(rules, r)
		}
	}
	for _, r := range slices.Backward(rules) {
		if r.Action == action && openCodeGlob(r.Resource).MatchString(strings.ReplaceAll(target, `\`, "/")) {
			return r, r.Effect == "deny"
		}
	}
	return openCodePolicyRule{}, false
}

// openCodeGlob is pattern as OpenCode 2.3.2 matches a resource with it (read
// in its code): `\` as `/`, `*` any run of characters, `?` one, a trailing
// ` *` optional, the whole value, case kept.
func openCodeGlob(pattern string) *regexp.Regexp {
	var b strings.Builder
	for _, r := range strings.ReplaceAll(pattern, `\`, "/") {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	s := b.String()
	if rest, ok := strings.CutSuffix(s, " .*"); ok {
		s = rest + "( .*)?"
	}
	return regexp.MustCompile("(?s)^" + s + "$")
}

// openCodeRulesDeny is the last of rules whose action and resource match,
// where it denies.
func openCodeRulesDeny(rules []openCodePolicyRule, action, target string) (openCodePolicyRule, bool) {
	for _, r := range slices.Backward(rules) {
		if openCodeGlob(r.Action).MatchString(action) && openCodeGlob(r.Resource).MatchString(target) {
			return r, r.Effect == "deny"
		}
	}
	return openCodePolicyRule{}, false
}

// openCodeDenial says that r, a policy denying something of the run's, stops
// what.
func openCodeDenial(r openCodePolicyRule, what string) string {
	return fmt.Sprintf("%s's policies deny %s %q (effect deny), which stops %s", r.doc, r.Action, r.Resource, what)
}

// openCodePluginStopped is what of home's keeps the run's plugin p from
// loading: a policy denying plugin.use on it, a document's removal of it by
// a pattern naming its id ([openCodeIDMatches]), which the run's own entries
// after it would undo (2.3.2 keeps the removal as written in config.get), or a
// plugin of the box's with its id, without a word in the run (under the tool
// environment's, the model's shell saw what that takes out; measured).
func openCodePluginStopped(home openCodeHome, p string) []string {
	var said []string
	if r, denied := openCodePolicyDenies(home.docs, "plugin.use", p); denied {
		said = append(said, openCodeDenial(r, "the run's plugin "+p))
	}
	id := openCodePluginIDs()[path.Base(p)]
	for _, other := range home.plugins {
		if other.ID == id {
			said = append(said, other.inPlaceOf("the run's plugin "+p))
		}
	}
	for _, d := range home.docs {
		for _, raw := range d.Info.Plugins {
			var entry string
			if json.Unmarshal(raw, &entry) != nil {
				continue
			}
			if removed, ok := strings.CutPrefix(entry, "-"); ok && openCodeIDMatches(removed, id) {
				said = append(said, fmt.Sprintf("%s's plugins remove %q, the run's plugin %s, which the run never "+
					"loads back", d.Path, entry, p))
			}
		}
	}
	return said
}

// openCodeGiven is what a launch gives its run of its own that what the box brings could take
// away: its model, its MCP servers, its seat skills by the names they are listed under, its
// plugins by their directories, and the rules it states for every agent (top) and for its
// own (agent).
type openCodeGiven struct {
	model      string
	servers    map[string]sandbox.MCPServer
	skills     []string
	plugins    []string
	top, agent []openCodePolicyRule
}

// openCodeCallPolicies are the policies that judge a tool's call, each by itself: a denied
// `tool.use` refuses it, and a denied `experimental.tool.auto` makes it ask, which a headless
// run refuses, whatever the other allows (2.7.0; 2.3.2 knows no such policy and drops it).
var openCodeCallPolicies = []string{"tool.use", "experimental.tool.auto"}

// openCodePolicy refuses a run home ([openCodeAsked]) would take something of given's from, naming the
// document and the rule of each ([openCodeTaken]).
func openCodePolicy(home openCodeHome, given openCodeGiven) error {
	said := openCodeTaken(home, given)
	if len(said) == 0 {
		return nil
	}
	return fmt.Errorf("executor: this box's OpenCode takes away what the run works by, and no run there would say "+
		"what did: %s; remove that policy, permission rule, plugin or server, or allow after the deny what it denies",
		strings.Join(said, "; "))
}

// openCodeTaken is what home would take from a run of what its launch gives it, a sentence each: where it
// would deny one of given's plugins, its seat skills (skill.use), its own MCP server
// (mcp.use), a call of either's or its model, or, under the run's own rules
// (top and agent), its agent the `skill` permission for a seat skill, which
// hides it, or a tool of the bridge, ranked without the run's agent rules,
// which would otherwise override it (each measured on 2.3.2), or where it
// switches that agent off or has a server of Crewlet's name.
func openCodeTaken(home openCodeHome, given openCodeGiven) []string {
	docs, resolved, top, agent := home.docs, home.rules(given.top), given.top, given.agent
	var said []string
	deny := func(action, target, what string) bool {
		r, denied := openCodePolicyDenies(docs, action, target)
		if denied {
			said = append(said, openCodeDenial(r, what))
		}
		return denied
	}
	denyCall := func(call, what string) bool {
		return slices.ContainsFunc(openCodeCallPolicies, func(policy string) bool { return deny(policy, call, what) })
	}
	for _, p := range given.plugins {
		said = append(said, openCodePluginStopped(home, p)...)
	}
	if provider, _ := sandbox.ModelProvider(given.model); provider != "" {
		what := "the run's model " + given.model
		deny("provider.use", provider, what)
		// Judged on a sign-in as `<provider>` or, where it names an account, `<provider>#<account>`:
		// which of the two the run's is, its login alone says, so only a rule over both is certain.
		if _, bare := openCodePolicyDenies(docs, "integration.use", provider); bare {
			deny("integration.use", provider+"#\x00", what)
		}
	}
	if doc, entry := home.takenOut(openCodeSkillTool); entry != "" && len(given.skills) > 0 {
		said = append(said, fmt.Sprintf("%s's plugins entry %q takes out OpenCode's own %s, which loads the seat's skills",
			doc, entry, openCodeSkillTool))
	}
	for _, skill := range given.skills {
		deny("skill.use", skill, "the seat skill "+skill)
		denyCall("skill:"+skill, "the loading of the seat skill "+skill)
		if r, denied := openCodePermissionDenies(docs, top, agent, "skill", skill); denied {
			said = append(said, fmt.Sprintf("%s's %s denies skill %q, which hides the seat skill %s from the "+
				"run's agent %s", r.doc, r.key, r.Resource, skill, openCodeAgent))
		} else if r, denied := openCodeRulesDeny(resolved, "skill", skill); denied {
			said = append(said, fmt.Sprintf("%s deny skill %q, which hides the seat skill %s: an agent file "+
				"config.get does not list (.opencode/agent/%s.md or agents/%s.md) holds that rule", r.doc,
				r.Resource, skill, openCodeAgent, openCodeAgent))
		}
	}
	// A DOCUMENT'S SWITCH OF THE RUN'S AGENT, which the run's own entry replaces
	// whole (measured on 2.3.2: the agent ran under the home's `disable: true`), so
	// the run would switch back on what a person switched off. The last document
	// that sets it decides, as OpenCode merges them in config.get's order. What no
	// document says, an agent file's switch among it, OpenCode's own answer does.
	agentOff := ""
	for _, d := range docs {
		if v := d.Info.Agents[openCodeAgent].Disabled; v != nil {
			agentOff = map[bool]string{true: d.Path, false: ""}[*v]
		}
	}
	if agentOff != "" {
		said = append(said, fmt.Sprintf("%s switches the agent %s off (agent.%s.disable), the agent the run is",
			agentOff, openCodeAgent, openCodeAgent))
	} else if doc, entry := home.takenOut(openCodeAgents); home.agentless && entry != "" {
		said = append(said, fmt.Sprintf("%s's plugins entry %q takes out OpenCode's own %s, which brings the agent %s, the "+
			"agent the run is", doc, entry, openCodeAgents, openCodeAgent))
	} else if home.agentless {
		said = append(said, fmt.Sprintf("OpenCode has no agent %s there, the agent the run is: an agent file (agents/%s.md, "+
			"say) switches it off", openCodeAgent, openCodeAgent))
	}
	for _, name := range crewletServers(given.servers) {
		// A SERVER OF THAT NAME IS ANOTHER'S, or its switch: of each name OpenCode keeps the
		// last document's alone, the run's over a person's, and /etc/opencode's over the run's,
		// which then stood in for the bridge with `mcp.list` reading as ever (measured on 2.3.2).
		for _, d := range docs {
			if _, declared := d.Info.MCP.Servers[name]; declared {
				said = append(said, fmt.Sprintf("%s has an MCP server %s of its own, the name of Crewlet's, which the "+
					"run's tools go through, and OpenCode keeps one of each name", d.Path, name))
			}
		}
		deny("mcp.use", name, "Crewlet's MCP server "+name+", which the run's tools go through")
		// A tool the bridge has not listed yet is held to by a name no rule
		// spells, which only a pattern covering every tool of the server matches.
		for _, tool := range append(slices.Clone(given.servers[name].Tools), "\x00") {
			action := openCodeToolPrefix(name) + "_" + tool
			if r, denied := openCodePermissionDenies(docs, top, nil, action, "*"); denied {
				said = append(said, fmt.Sprintf("%s's %s denies %q, which takes Crewlet's MCP server %s's tools away",
					r.doc, r.key, r.Action, name))
				break
			}
			if r, denied := openCodeRulesDeny(resolved, action, "*"); denied {
				said = append(said, fmt.Sprintf("%s deny %q, which takes Crewlet's MCP server %s's tools away: an "+
					"agent file config.get does not list holds that rule", r.doc, r.Action, name))
				break
			}
			if denyCall(action+":*", "the calls of Crewlet's MCP server "+name+"'s tools") {
				break
			}
		}
	}
	return said
}
