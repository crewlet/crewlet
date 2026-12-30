package executorkeep

import (
	"errors"
	"strings"
)

// ClaudeServers is the MCP servers a file of Claude Code's holds, an entry a server, so that two runs of
// a seat each land their own and a person deletes one alone: those under `mcpServers`, and, of its state
// (`~/.claude.json`), those a directory has there under `projects`. Every other key is one entry, and so
// is a directory that holds more than servers.
//
// AN ENTRY'S TEXT IS A FILE OF ITS OWN that holds the server where it stands, and Join lays them out, as
// [ClaudeSettings] has it: another layout comes back in that one, less a list of servers that has none.
var ClaudeServers Format = claudeServers{}

type claudeServers struct{}

func (claudeServers) Name() string { return "claude_servers" }

// AnyOrder is [ClaudeSettings]': Claude Code writes the parts of a server it knows in an order of its own.
func (claudeServers) AnyOrder(text string) string { return claudeSettings{}.AnyOrder(text) }

// Where servers stand.
const (
	serversHeld     = "mcpServers"
	serversProjects = "projects"
)

// serversDirectoryMax is the most of a key a directory's name has: what [EntryKeyMaxBytes] leaves of it
// beside a server's digest.
const serversDirectoryMax = EntryKeyMaxBytes - len(serversProjects+".:~") - settingsDigestLen

// Split keys a server `mcpServers.<name>`, or `projects.<directory>:<name>`, and what is kept whole by
// where it stands.
func (claudeServers) Split(content string) ([]Entry, error) {
	file, err := readSettings(content)
	if err != nil {
		return nil, err
	}
	if file.kind != '{' {
		return nil, errors.New("not one JSON object")
	}
	var out []Entry
	add := func(key string, file *settingsValue) {
		out = append(out, Entry{Key: key, Text: strings.TrimSuffix(file.print(), "\n")})
	}
	for i, name := range file.names {
		held := file.values[i]
		switch {
		case name == serversHeld && held.kind == '{':
			at := serversHeld + "."
			for j, server := range held.names {
				add(at+settingsKey(server, "-_.", EntryKeyMaxBytes-len(at)), objectOf(name, objectOf(server, held.values[j])))
			}
		case name == serversProjects && held.kind == '{':
			for j, dir := range held.names {
				at, in := serversProjects+"."+serversDirectory(dir), held.values[j]
				servers := in.member(serversHeld)
				if in.kind != '{' || len(in.names) != 1 || servers == nil || servers.kind != '{' {
					add(at, objectOf(name, objectOf(dir, in)))
					continue
				}
				for k, server := range servers.names {
					add(at+":"+settingsKey(server, "-_.", EntryKeyMaxBytes-len(at+":")),
						objectOf(name, objectOf(dir, objectOf(serversHeld, objectOf(server, servers.values[k])))))
				}
			}
		default:
			add(settingsKey(name, "-_", EntryKeyMaxBytes), objectOf(name, held))
		}
	}
	return out, nil
}

// serversDirectory is dir in an entry's key: the box's home as `~`, and a digest for one a key does not
// take or has no room for.
func serversDirectory(dir string) string {
	if below, ok := strings.CutPrefix(dir, BoxHome); ok && (below == "" || below[0] == '/') {
		if below == "" || settingsKey(below, "-_./", serversDirectoryMax-len("~")) == below {
			return "~" + below
		}
	}
	return settingsKey(dir, "-_./", serversDirectoryMax)
}

// Join is the entries' servers in one file. Of two that say one the later holds.
func (claudeServers) Join(entries []Entry) string {
	file := &settingsValue{kind: '{'}
	for _, e := range entries {
		if server, err := readSettings(e.Text); err == nil { // else no text Split gave
			file = file.withServers(server)
		}
	}
	return file.print()
}

// withServers is v with more put into it, both what stands at: an object by its members as far down as one
// holds several entries, and more in v's place from there.
func (v *settingsValue) withServers(more *settingsValue, at ...string) *settingsValue {
	last := 0 // how far down that is: the file,
	if len(at) > 0 && at[0] == serversHeld {
		last = 1 // the list of servers,
	} else if len(at) > 0 && at[0] == serversProjects {
		last = 3 // and that of each directory
	}
	if v == nil || v.kind != '{' || more.kind != '{' || len(at) > last {
		return more
	}
	for i, name := range more.names {
		v.set(name, v.member(name).withServers(more.values[i], append(at, name)...))
	}
	return v
}
