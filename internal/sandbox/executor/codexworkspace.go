package executor

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A RUN WRITES IN THE `.codex` OF THE DIRECTORY IT STARTS IN is the seat's too, as Claude Code's
// `.claude` there is (claudeworkspace.go): a person's project keeps its settings, subagents, hooks and
// command rules, and a box's workspace goes with the box.
//
// CODEX LOADS NONE OF IT FROM A DIRECTORY NOBODY TRUSTS, where it reads that directory's instructions and
// skills alone (measured, 0.180.0). A person is asked once; for a run its launch answers
// ([codexStartAsked]), on the command line, so nothing of it stays in the home's settings. NOT FOR A
// REPOSITORY'S CHECKOUT: whose files those are is not the launch's to vouch for.

// codexWorkFolder is where the set keeps that directory's `.codex`, and where every box has it.
const codexWorkFolder = sandbox.WorkspaceSubdir + "/" + codexFolder

// codexWorkConfigStored is where the set keeps the settings of that directory.
const codexWorkConfigStored = codexWorkFolder + "/config.toml"

// codexWorkFolderScope holds what of that `.codex` no other scope does. Codex keeps nothing of its own
// there (read, rust-v0.180.0).
var codexWorkFolderScope = memoryScope{Dir: codexWorkFolder, Kind: executorkeep.FileConfig, Shared: true, Around: true,
	WorkspaceRepo: true,
	Folder:        &memoryFolder{Own: []string{"**/__pycache__"}, Trees: fetchedTrees}}

// codexWorkConfig is that directory's config.toml, held to what the home's is and, since Codex ranks it over
// that, where a launch writes what it gives its run, to [codexWorkOverrules].
var codexWorkConfig = layeredFile{Refuses: codexSettingRefused, Faults: codexConfigFaultsOf(codexWorkReadsCommand), AtLaunch: true,
	MovesPoint: codexMovesPoint}

// codexWorkOverrules is what the setting name, holding table where it is one, does there to what a launch
// writes into the home's file, "" for nothing. Codex puts this file's servers over the home's a key at a
// time, so that any key of a server the launch gives changes that server.
func codexWorkOverrules(name string, table map[string]any, given []string) string {
	switch name {
	case codexInstructionsKey:
		return "stands in the place of the run's own instructions"
	case "mcp_servers":
		for _, server := range slices.Sorted(maps.Keys(table)) {
			if slices.Contains(given, server) {
				return "changes the server " + server + ", which the launch gives the run"
			}
		}
	}
	return ""
}

// codexWorkReadsCommand is [codexReadsCommand] for that directory's settings, over the home's as they lie:
// Codex is asked in a directory made for it, which it trusts. THAT ONE STANDS BEFORE [codexAside] LINKS
// what the home's settings name, or one that names the workspace would have it be the real one.
func codexWorkReadsCommand(paths Paths, switches string) string {
	q := shellword.Quote
	work := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	return codexReadsLaid(paths, switches, `gw=$gt/box/`+codexWorkFolder+`; mkdir -p "$gw" && mv -f "$gf" "$gw/config.toml" || exit 1
gf=$gt/home.toml; if [ -e `+q(paths.CodexLiveConfig())+` ]; then cat `+q(paths.CodexLiveConfig())+`; fi > "$gf" || exit 1
`+codexAside(paths, ` "$gw/config.toml"`)+`beside `+q(work+"/"+codexFolder)+` "$gw"; beside `+q(work)+` "$gt/box/`+sandbox.WorkspaceSubdir+`"; beside `+q(paths.Home)+` "$gt/box"
cd "$gt/box/`+sandbox.WorkspaceSubdir+`" || exit 1
`+codexHere+"\n", " "+codexTrustsHere())
}

// codexUndecided is in Codex's words for loading none of a directory's `.codex` because nobody said whether
// to trust it, and not in those for one that is not to be (read, config/src/loader/mod.rs at rust-v0.171.0
// and rust-v0.180.0). A directory of which a later release says it otherwise is left as it is.
const codexUndecided = " as a trusted project in "

// codexStartOwn is the shell that tells whether the directory it stands in has a `.codex` of its own. BEHIND A
// LINK THERE lie another place's files, a repository's perhaps, and nothing the seat keeps.
const codexStartOwn = "[ -d .codex ] && [ ! -L .codex ]"

// codexHere is the shell that sets gc to the directory it stands in, by the path Codex knows it by (its real
// one, measured), escaped for a quoted string of JSON or of TOML.
const codexHere = `gc=$(pwd -P | sed 's/[\\"]/\\&/g')`

// codexTrusts is the setting by which Codex trusts the directory at, a quoted string of its configuration.
func codexTrusts(at string) string { return "projects={" + at + `={trust_level="trusted"}}` }

// codexTrustsHere is that for the directory [codexHere] found, an argument of Codex's in the shell's words.
func codexTrustsHere() string {
	return `-c "` + strings.ReplaceAll(codexTrusts(`"$gc"`), `"`, `\"`) + `"`
}

// codexStartAsked is what Codex said of a start directory nobody decided about, asked as if it were trusted
// ([codexGuardCommand]).
type codexStartAsked struct {
	at    string          // that directory, a quoted string of its configuration
	read  codexConfigRead // what it loads then
	rules []string        // each file of command rules there that it can't read, from that directory
}

// dir is that directory.
func (a codexStartAsked) dir() string {
	var dir string
	_ = json.Unmarshal([]byte(a.at), &dir) // the shell's own quoting ([codexHere])
	return dir
}

// keptOut is why the launch leaves that directory untrusted, "" where it trusts it. What the seat keeps
// there was judged as it was laid, so what counts here is what THE BOX'S SETUP left, whose runs go on as
// they did: one Codex can't read would end them, a file of rules it can't read costs every rule there is
// ([codexFaults]), and a setting may change what the launch gives the run, its servers given among it.
// config is the home's settings that were asked about beside it.
func (a codexStartAsked) keptOut(given []string, config string) string {
	switch {
	case a.read.Error != nil:
		return "it can't read them: " + codexSaid(a.read.Error.Message, config)
	case a.read.Result == nil:
		return "it did not say whether it can read them: " + a.read.silence()
	case len(a.rules) > 0:
		return "it can't read the command rules " + words.And(a.rules)
	}
	own := a.read.ownOf(a.dir())
	servers := map[string]any{}
	for name, entry := range own.Config.MCPServers {
		if string(entry) != "null" {
			servers[name] = entry
		}
	}
	if does := codexWorkOverrules("mcp_servers", servers, given); does != "" {
		return "its config.toml " + does
	}
	if own.instructs() {
		return "its " + codexInstructionsKey + " " + codexWorkOverrules(codexInstructionsKey, nil, given)
	}
	return ""
}

// codexStartUnread is what the error stream of a run says of a `.codex` its launch left untrusted in dir.
func codexStartUnread(dir, why string) string {
	return fmt.Sprintf("crewlet: Codex loads no settings, subagents, hooks or command rules of %s/%s in this run: %s",
		dir, codexFolder, why)
}

// ownOf is the layer of dir's own `.codex`, the zero one where r has none.
func (r codexConfigRead) ownOf(dir string) codexConfigLayer {
	if r.Result != nil {
		for _, l := range r.Result.Layers {
			if l.Name.Type == "project" && l.Name.DotCodexFolder == path.Join(dir, codexFolder) {
				return l
			}
		}
	}
	return codexConfigLayer{}
}

// undecided reports whether Codex loads nothing of dir's own `.codex` because nobody said whether to trust it.
func (r codexConfigRead) undecided(dir string) bool {
	return strings.Contains(r.ownOf(dir).DisabledReason, codexUndecided)
}
