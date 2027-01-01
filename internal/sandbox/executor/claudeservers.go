package executor

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jsonobject"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE MCP SERVERS A SEAT'S RUNS ADD are in its later ones, as a person's are in their next session. Claude
// Code keeps them in its state, `~/.claude.json`, beside the machine's ids and what it has asked and shown:
// the user's under `mcpServers`, which are all its cloud runner seeds a session with of that file, and,
// `claude mcp add`'s default, those of the directory it ran in under `projects` (each measured on 2.1.358).
// A run starts in the workspace or a checkout below it, so the home's directories are kept, no other.
//
// ONE THAT CAN'T START COSTS ITSELF ALONE, so no server is asked about, as a setting is ([claudeFaults]);
// one that never answers holds each start up for 30 seconds, as it does a person's.

// claudeServersStored is where the set keeps them: by the name of the file they are of, wherever a box has it.
const claudeServersStored = ".claude.json"

// Where Claude Code's state holds servers.
const (
	claudeServersHeld   = "mcpServers"
	claudeStateProjects = "projects"
)

var claudeServersScope = memoryScope{Dir: claudeServersStored, Kind: executorkeep.FileConfig, File: true, Shared: true,
	Part: &filePart{At: claudeStateAt, Of: claudeServersOf, With: claudeServersWith}}

// claudeStateAt is the file the run's Claude Code keeps its state in, by the look its script takes
// ([claudeHomeShell]): the home's own, or one its folder holds in that one's place, `.config.json` before
// `.claude.json`. One in a person's folder is theirs, and one behind a link is where they keep it.
func claudeStateAt(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, homeSide, error) {
	q := shellword.Quote
	res, err := box.Exec(ctx, homeInsideShell(paths.Home)+"chd="+q(paths.ClaudeConfigDir())+" chh="+q(paths.ClaudeState())+"\n"+
		claudeStateShell, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", homeUnknown, fmt.Errorf("executor: finding the file Claude Code keeps its state in: %w", err)
	}
	side, name := homeInside, ""
	if said := res.Stdout; said != "" {
		side, name = homeSide(said[0]-'0'), said[1:]
	}
	switch {
	case side != homeInside:
		return "", side, nil
	case name != "":
		return paths.ClaudeConfigDir() + "/" + name, side, nil
	}
	return paths.ClaudeState(), side, nil
}

// claudeStateShell prints the [homeSide] of that file, and after it its name where it is one of the folder
// $chd: nothing where it is the home's own, $chh.
const claudeStateShell = `chsaid() { printf '%s' "$1"; exit 0; }
crinhome "$chd"; chi=$?; [ $chi != 2 ] || chsaid 2
for chn in .config.json .claude.json; do chs=$chd/$chn
  if [ $chi = 1 ]; then [ ! -f "$chs" ] || [ -L "$chs" ] || chsaid 1
  elif [ -L "$chs" ]; then [ "$chn" = .claude.json ] && [ "$(readlink "$chs")" = "$chh" ] || chsaid 3
  elif [ -f "$chs" ]; then chsaid "0$chn"
  elif [ -e "$chs" ]; then chsaid 2; fi
done
[ ! -L "$chh" ] || chsaid 3
[ ! -e "$chh" ] || [ -f "$chh" ] || chsaid 2`

// claudeServersOf is the servers of whole, Claude Code's state, the seat keeps ([filePart.Of]), as a state
// file of them alone. A list of servers that is none is an error, never an empty one: what the seat has
// stored would be read as deleted.
func claudeServersOf(paths Paths, whole string) (string, error) {
	state, err := claudeStateMembers(whole)
	if err != nil {
		return "", err
	}
	servers, _, err := claudeObject(state, claudeServersHeld)
	if err != nil {
		return "", err
	}
	projects, _, err := claudeObject(state, claudeStateProjects)
	if err != nil {
		return "", err
	}
	var kept []jsonobject.Member
	for i, p := range projects {
		if i != jsonobject.Last(projects, p.Key) || !within(p.Key, claudeProjectsHome(paths)) {
			continue
		}
		var project, its []jsonobject.Member
		if project, _, err = claudeObject(projects, p.Key); err != nil {
			return "", err
		}
		if its, _, err = claudeObject(project, claudeServersHeld); err != nil {
			return "", err
		}
		kept = jsonobject.Set(kept, -1, p.Key, jsonobject.Set(nil, -1, claudeServersHeld, its))
	}
	entries, err := executorkeep.ClaudeServers.Split(string(jsonobject.Join(jsonobject.Set(
		jsonobject.Set(nil, -1, claudeServersHeld, servers), -1, claudeStateProjects, kept))))
	return executorkeep.ClaudeServers.Join(entries), err
}

// claudeServersWith is whole with part, a state file of servers alone, in the place of those the seat keeps
// of it ([filePart.With]): every other member as it stood, a directory's own among them. What stands in the
// place of a list, a directory or all of those and is none goes, so that the servers read back.
func claudeServersWith(paths Paths, whole, part string) (string, error) {
	if has, err := claudeServersOf(paths, whole); err == nil && has == part {
		return whole, nil
	}
	state, err := claudeStateMembers(whole)
	if err != nil {
		return "", err
	}
	given, err := claudeStateMembers(part)
	if err != nil {
		return "", err
	}
	servers, _, _ := claudeObject(given, claudeServersHeld)
	if held := jsonobject.Last(state, claudeServersHeld); held >= 0 || len(servers) > 0 {
		state = jsonobject.Set(state, held, claudeServersHeld, servers)
	}
	its := map[string][]jsonobject.Member{} // each directory's servers, by the path Claude Code has it by
	var dirs []string
	of, _, _ := claudeObject(given, claudeStateProjects)
	for _, d := range of {
		project, _, _ := claudeObject(of, d.Key)
		dir := d.Key
		if within(dir, paths.Home) {
			dir = claudeProjectsHome(paths) + strings.TrimPrefix(dir, paths.Home)
		}
		its[dir], _, _ = claudeObject(project, claudeServersHeld)
		dirs = append(dirs, dir)
	}
	projects, at, _ := claudeObject(state, claudeStateProjects)
	for _, p := range projects {
		if _, has := its[p.Key]; !has && within(p.Key, claudeProjectsHome(paths)) {
			dirs = append(dirs, p.Key)
		}
	}
	for _, dir := range dirs {
		project, stands, err := claudeObject(projects, dir)
		if held := jsonobject.Last(project, claudeServersHeld); err != nil || held >= 0 || len(its[dir]) > 0 {
			projects = jsonobject.Set(projects, stands, dir, jsonobject.Set(project, held, claudeServersHeld, its[dir]))
		}
	}
	if at >= 0 || len(projects) > 0 {
		state = jsonobject.Set(state, at, claudeStateProjects, projects)
	}
	return string(jsonobject.Join(state)), nil
}

// claudeProjectsHome is the home as Claude Code names a directory of it: by its real path.
func claudeProjectsHome(paths Paths) string { return cmp.Or(paths.Real, paths.Home) }

// claudeStateMembers is the members of whole, a state file: none of an empty one, which Claude Code starts
// afresh.
func claudeStateMembers(whole string) ([]jsonobject.Member, error) {
	whole = strings.TrimSpace(strings.TrimPrefix(whole, "\uFEFF"))
	if whole == "" {
		return nil, nil
	}
	return jsonobject.Members([]byte(whole))
}

// claudeObject is [jsonobject.Object], a null being none.
func claudeObject(members []jsonobject.Member, key string) ([]jsonobject.Member, int, error) {
	if at := jsonobject.Last(members, key); at >= 0 && string(members[at].Value) == "null" {
		return nil, at, nil
	}
	return jsonobject.Object(members, key)
}

// claudeServersFile is a file of servers, that state's or the `.mcp.json` of the directory a run starts in or of the home.
var claudeServersFile = layeredFile{Refuses: claudeServerRefused}

// claudeServerRefused is why no run has e, a server of the seat's ([layeredFile.Refuses]): it goes by the name
// of one of the launch's, or its tools do. Claude Code calls the tool `say` of a server `crewlet__x`
// `mcp__crewlet__x__say`, which is a tool of `crewlet`'s to every rule of a run's (measured, 2.1.358), and so
// does Qwen Code (read, 0.28.4 and 0.35.1).
func claudeServerRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	for _, name := range claudeServerNames(e) {
		for _, own := range in.own.Servers {
			if strings.HasPrefix(claudeToolPrefix(name)+"__", claudeToolPrefix(own)+"__") {
				return executorkeep.LeftOverrules, "has the name of the run's own server " + own + ", or its tools have"
			}
		}
	}
	return "", ""
}

// claudeServerNames is the name of each server e holds, an entry of [executorkeep.ClaudeServers].
func claudeServerNames(e executorkeep.Entry) []string {
	file, _ := claudeStateMembers(e.Text)
	lists := [][]jsonobject.Member{file}
	projects, _, _ := claudeObject(file, claudeStateProjects)
	for _, p := range projects {
		project, _, _ := claudeObject(projects, p.Key)
		lists = append(lists, project)
	}
	var names []string
	for _, in := range lists {
		servers, _, _ := claudeObject(in, claudeServersHeld)
		for _, s := range servers {
			names = append(names, s.Key)
		}
	}
	return names
}
