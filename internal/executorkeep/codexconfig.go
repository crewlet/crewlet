package executorkeep

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/tomltext"
)

// CodexConfig is the settings a home holds for Codex (`~/.codex/config.toml`), an entry a setting, so that
// two runs of a seat each land their own and a person deletes one alone: what a table holds by each of its
// names, and where several settings stand under one of them each of these: a variable or a pattern of the
// environment its commands get, a hook, a skill's switch, and of a server whether a run ends without it.
//
// AN ENTRY'S TEXT IS A config.toml OF ITS OWN that holds the setting where it stands, so that it reads
// without the rest, in the one layout of [tomltext.Encode]. ITS VALUE IS WHAT IS KEPT: no comment is, nor a
// table or a list of settings that holds none. Which names Codex knows, and what each may hold, it alone
// says.
var CodexConfig Format = codexConfig{}

type codexConfig struct{}

func (codexConfig) Name() string { return "codex_config" }

// Where settings stand that an entry holds in another way than one by its name in a table.
const (
	codexServers  = "mcp_servers"
	codexRequired = "required"
	codexProjects = "projects"
	codexPolicy   = "shell_environment_policy"
	codexSet      = "set"
	codexHooks    = "hooks"
	codexSkills   = "skills"
)

// codexTableMax is the most of a key that a table's name has: what [EntryKeyMaxBytes] leaves of it beside
// the digest of one of its settings.
const codexTableMax = EntryKeyMaxBytes - len(".~") - settingsDigestLen

// codexApart reports whether the table at place, the names that lead to it, is several settings: each of the
// file's, and in these a server, what the commands' environment is given and by which patterns, and what is
// said of the hooks.
func codexApart(place ...string) bool {
	switch len(place) {
	case 1:
		return true
	case 2:
		return place[0] == codexServers || place[0] == codexPolicy && (place[1] == codexSet || place[1] == "filters") ||
			place[0] == codexHooks && place[1] == "state"
	}
	return false
}

// codexListed reports whether the list at place is several settings: an event's hooks, and the skills'
// switches.
func codexListed(place ...string) bool {
	return len(place) == 2 && (place[0] == codexHooks || place[0] == codexSkills && place[1] == "config")
}

// Split keys a setting by where it stands, `model`, `features.<name>`, `mcp_servers.<name>`,
// `shell_environment_policy.set.<NAME>`, and by a digest where it has no name a person knows it by:
// `hooks.<Event>/<digest>`, `skills.config/<digest>`. They come by their names, a list's in its own order.
func (codexConfig) Split(content string) ([]Entry, error) {
	var file map[string]any
	if err := tomltext.Decode(content, &file); err != nil {
		return nil, errors.New("not TOML" + tomltext.Fault(err))
	}
	var out []Entry
	last := map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(file)) {
		eachCodexSetting(name, file[name], func(key string, value any, place ...string) {
			for _, in := range slices.Backward(place) {
				value = map[string]any{in: value}
			}
			last[key] = len(out)
			out = append(out, Entry{Key: key, Text: strings.TrimSuffix(codexText(value), "\n")})
		})
	}
	// OF TWO THAT SAY ONE SETTING THE LATER HOLDS, as Codex takes a skill's switch, and a hook said twice is one.
	once := out[:0]
	for i, e := range out {
		if last[e.Key] == i {
			once = append(once, e)
		}
	}
	return once, nil
}

// eachCodexSetting hands yield each setting of value, which the file holds by name: its key, what it holds,
// and the names that lead there.
func eachCodexSetting(name string, value any, yield func(key string, value any, place ...string)) {
	key := settingsKey(name, "-_", codexTableMax)
	table, apart := value.(map[string]any)
	if !apart {
		yield(key, value, name)
		return
	}
	key += "."
	for _, member := range slices.Sorted(maps.Keys(table)) {
		held := table[member]
		in, isTable := held.(map[string]any)
		items, isList := codexTables(held)
		switch {
		case name == codexProjects:
			yield(key+serversDirectory(member), held, name, member)
		case isTable && name == codexServers:
			server := key + settingsKey(member, "-_", EntryKeyMaxBytes-len(key+"."+codexRequired))
			rest := maps.Clone(in)
			delete(rest, codexRequired)
			required, says := in[codexRequired]
			if len(rest) > 0 || !says {
				yield(server, rest, name, member)
			}
			if says {
				yield(server+"."+codexRequired, required, name, member, codexRequired)
			}
		case isTable && codexApart(name, member):
			for _, each := range slices.Sorted(maps.Keys(in)) {
				at := key + member + "/" + codexDigest(each)
				if member == codexSet {
					at = key + member + "." + settingsKey(each, "-_", EntryKeyMaxBytes-len(key+member+"."))
				}
				yield(at, in[each], name, member, each)
			}
		case isList && codexListed(name, member):
			list := key + settingsKey(member, "-_", EntryKeyMaxBytes-len(key+"/")-settingsDigestLen) + "/"
			for _, item := range items {
				for _, one := range codexItems(name, item) {
					yield(list+codexDigest(one.says), []any{one.item}, name, member)
				}
			}
		default:
			more := "-_.@"
			if name == codexServers || name == codexPolicy {
				more = "-_" // a dot parts what one of these holds from what stands in it
			}
			yield(key+settingsKey(member, more, EntryKeyMaxBytes-len(key)), held, name, member)
		}
	}
}

// codexItem is an item of a list that is a setting, and what tells it from the list's others.
type codexItem struct {
	item map[string]any
	says string
}

// codexItems is the settings that item is, one of the list the table name holds. A GROUP OF HOOKS IS ONE
// EACH, with what it says of them. A SKILL'S SWITCH is told by which skill it switches, as Codex tells two
// apart (0.180.0, read): by its name or by its path, and passes over one that says both or neither.
func codexItems(name string, item map[string]any) []codexItem {
	if name == codexSkills {
		called, named := item["name"].(string)
		path, placed := item["path"].(string)
		switch {
		case named && !placed:
			return []codexItem{{item, "name " + strings.TrimSpace(called)}}
		case placed && !named:
			return []codexItem{{item, "path " + path}}
		}
		return []codexItem{{item, codexText(item)}}
	}
	hooks, grouped := codexTables(item[codexHooks])
	if !grouped {
		return []codexItem{{item, codexText(item)}}
	}
	var out []codexItem
	for _, hook := range hooks {
		one := codexGroup(item, hook)
		out = append(out, codexItem{one, codexText(one)})
	}
	return out
}

// codexGroup is a group of hooks with hooks in place of its own.
func codexGroup(group map[string]any, hooks ...map[string]any) map[string]any {
	out := maps.Clone(group)
	out[codexHooks] = hooks
	return out
}

// EntryName is the setting of key as a person knows it: without the digest that tells it from the others
// that stand where it does.
func (codexConfig) EntryName(key string) string {
	if strings.HasPrefix(key, codexProjects+".") {
		return key // whose slashes are a directory's
	}
	name, _, _ := strings.Cut(key, "/")
	return name
}

// Join is the entries' settings in one file. Of two that say one setting the later holds.
func (codexConfig) Join(entries []Entry) string {
	file, groups := map[string]any{}, map[string]map[string]any{}
	for _, e := range entries {
		var more map[string]any
		if tomltext.Decode(e.Text, &more) == nil { // else no text Split gave
			codexJoined(file, more, groups)
		}
	}
	return codexText(file)
}

// codexJoined puts more into file, both what stands at place: a table by its names as far down as Split
// cuts, a hook into the group of its event that says the same of it, a skill's switch after those there,
// and elsewhere what more holds in place of file's. groups is every group put in, by its event and what it
// says.
func codexJoined(file, more map[string]any, groups map[string]map[string]any, place ...string) {
	for name, value := range more {
		here := append(slices.Clone(place), name)
		table, isTable := value.(map[string]any)
		items, isList := codexTables(value)
		switch {
		case isTable && codexApart(here...):
			had, ok := file[name].(map[string]any)
			if !ok {
				had = map[string]any{}
				file[name] = had
			}
			codexJoined(had, table, groups, here...)
		case isList && codexListed(here...):
			had, _ := codexTables(file[name])
			for _, item := range items {
				hooks, grouped := codexTables(item[codexHooks])
				if grouped = grouped && here[0] == codexHooks; grouped {
					says := name + "\n" + codexText(codexGroup(item))
					if same := groups[says]; same != nil {
						there, _ := codexTables(same[codexHooks])
						same[codexHooks] = append(there, hooks...)
						continue
					}
					groups[says] = item
				}
				had = append(had, item)
			}
			file[name] = had
		default:
			file[name] = value
		}
	}
}

// codexTables is value as a list of tables, false for what is none. The library reads one of headers as
// another type than one in brackets.
func codexTables(value any) ([]map[string]any, bool) {
	switch list := value.(type) {
	case []map[string]any:
		return list, true
	case []any:
		out := make([]map[string]any, len(list))
		for i, item := range list {
			table, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out[i] = table
		}
		return out, true
	}
	return nil, false
}

// codexText is table as a file, which one that was read from a file always can be.
func codexText(table any) string {
	text, _ := tomltext.Encode(table)
	return string(text)
}

// codexDigest is what a key holds of a setting that no name tells from the others there.
func codexDigest(says string) string { return FileDigest(says)[:settingsDigestLen] }
