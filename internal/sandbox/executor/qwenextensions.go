package executor

import (
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE EXTENSIONS A SEAT'S QWEN CODE RUNS INSTALL OR WRITE are in its later runs, as a person's are in their next
// session. ONE QWEN CODE FETCHED, from a repository, a marketplace, npm or an archive, is a package
// (memorypackages.go): the seat keeps where it is from, and a run whose box lacks it has Qwen Code install it
// again before it starts ([qwenExtensionsBring]). Any other is kept with its files: one a run wrote, or had Qwen
// Code copy from a directory of the box. One it linked is kept as the link, and one it installed for the directory
// a run starts in by that directory's declaration of it, which 0.28.4 doesn't know yet.
//
// WHAT NO START GOES ON WITH IS IN NO RUN (measured, 0.28.4 and 0.35.1): two extensions whose names differ by the
// case of a letter at most, and a switch written as Qwen Code doesn't write one. Nor is a declaration it can't
// read, which takes every extension from the run, the home's too. Whatever else is wrong with one costs itself.

// Where the set keeps the home's extensions, each in a directory of its name, which of them are switched on
// where, what else a person says of them, and those the directory a run starts in declares.
const (
	qwenExtensions        = qwenFolder + "/extensions"
	qwenSwitchesStored    = qwenExtensions + "/extension-enablement.json"
	qwenPreferencesStored = qwenExtensions + "/extension-preferences.json"
	qwenDeclaredStored    = qwenWorkFolder + "/extensions.json"
)

// The files an extension says by what it is called: its manifest, one of the Agent Plugins format, which goes
// before it, and the record of its install.
const (
	qwenManifest  = "qwen-extension.json"
	qwenPlugin    = "plugin.json"
	qwenInstalled = ".qwen-extension-install.json"
)

// qwenExtensionsScope holds the home's. Its OWN are the values a person gave an extension, which may be secret, where
// Qwen Code keeps a sign-in of its git's, and what an interrupted write leaves of the files beside them.
var qwenExtensionsScope = memoryScope{Dir: qwenExtensions, Kind: executorkeep.FileConfig, Shared: true,
	Folder: &memoryFolder{
		Own: []string{"**/.env", "**/.qwen-extension-git-credentials.json", "extension-enablement.json.*",
			"extension-preferences.json.*", "marketplaces.json.*", "**/__pycache__"},
		Trees: fetchedTrees,
		Packages: &packages{Record: qwenInstalled, Fetched: `^  "type": "(git|github-release|npm|archive-url)",?$`,
			Source: qwenSource},
	}}

// qwenSwitchesFile is which extensions are on, kept one at a time; qwenPreferencesFile what else a person says of
// them, whatever it holds; and qwenDeclaredFile those a directory declares.
var (
	qwenSwitchesFile    = layeredFile{Refuses: qwenSwitchRefused}
	qwenPreferencesFile = layeredFile{Refuses: func(executorkeep.Entry, layeredIn) (executorkeep.LeftOutReason, string) { return "", "" }}
	qwenDeclaredFile    = layeredFile{Refuses: qwenDeclarationRefused}
)

// How long a run waits for the extensions its box lacks before it starts, all of them together: as long as a Codex
// run for its plugins. And how many are installed side by side: each is some 1.5 s of one core, so a box of two
// gains nothing past two (measured, six small ones of 0.35.1: 9.4 s one at a time, then 6.3, 6.4 and 7.3 s at two,
// three and six), and the third goes on where another waits for a slow source.
const (
	qwenExtensionsFetch  = codexPluginsFetch
	qwenExtensionsAtOnce = 3
)

// qwenFetch is how the helper goes about it: each installed under Dir, AtOnce side by side, none past BoundMs.
type qwenFetch struct {
	Dir     string `json:"dir"`
	AtOnce  int    `json:"atOnce"`
	BoundMs int64  `json:"boundMs"`
}

// qwenExtensionsUnbrought is what a run's error stream says where the helper itself failed.
const qwenExtensionsUnbrought = "crewlet: the extensions this run's box lacks were not installed before it started " +
	"(above), so it goes without them"

// qwenExtensionsBring is the part of a run's script that has its helper (qwen_helper.mjs, `extensions`) bring the
// extensions the box lacks, in the background, so an end request is taken meanwhile. NO RUN ENDS OVER ONE: what did
// not come is a line of the run's stream ([qwenExtensionNotes]), and the seat's next run tries again.
func qwenExtensionsBring(paths Paths) string {
	q := shellword.Quote
	return "node " + q(paths.QwenHelper()) + " extensions " + q(paths.QwenHelperConfig()) + " < /dev/null &\n" +
		awaited("endbefore") + `wait "$cpid" || echo ` + q(qwenExtensionsUnbrought) + " >&2\n"
}

// qwenExtensionNotes are what the run's transcript says of the extensions that did not come, the helper's list.
func qwenExtensionNotes(listed json.RawMessage) []string {
	var left []struct {
		Name     string `json:"name"`
		Declared bool   `json:"declared"`
		Why      string `json:"why"`
	}
	_ = json.Unmarshal(listed, &left)
	var missing missingPlugins
	for _, e := range left {
		c := pluginCause{which: "which an earlier run installed", why: pluginWords(e.Why)}
		if e.Declared {
			c.which = "which .qwen/extensions.json declares"
		}
		missing.add(e.Name, c)
	}
	return fewPluginNotes(missing.notes("extension", notThere))
}

// qwenInstall is what an install record says of where its extension is from: what Qwen Code installs it by again,
// at its newest. Not what it had then (`gitCommit`, `releaseTag`), nor the sign-in it stored, which no set holds.
type qwenInstall struct {
	Source          string `json:"source"`
	Type            string `json:"type"`
	Ref             string `json:"ref,omitzero"`
	RegistryURL     string `json:"registryUrl,omitzero"`
	PluginName      string `json:"pluginName,omitzero"`
	AutoUpdate      bool   `json:"autoUpdate,omitzero"`
	AllowPreRelease bool   `json:"allowPreRelease,omitzero"`
}

// qwenLink is the type of a record that has its source read in the extension's place.
const qwenLink = "link"

// qwenInstallOf is what record says, nothing for one Qwen Code can't read.
func qwenInstallOf(record string) qwenInstall {
	var said qwenInstall
	if jsonv2.Unmarshal([]byte(record), &said, jsontext.AllowDuplicateNames(true)) != nil {
		return qwenInstall{}
	}
	return said
}

// qwenSource is [packages.Source]: a record less all but [qwenInstall], in the layout Qwen Code gives one.
func qwenSource(record string) string {
	said := qwenInstallOf(record)
	text, err := jsonv2.Marshal(said, jsontext.WithIndent("  "))
	if err != nil || said.Source == "" {
		return ""
	}
	return string(text)
}

// qwenExtension is an extension of the home: its name, and each file of its directory that gives it one.
type qwenExtension struct {
	dir, name string
	from      []string
}

// qwenExtensionsOf is each extension of files, a text by its stored path, in the order of their directories. ONE
// FETCHED OR LINKED IS NAMED AS ITS DIRECTORY, by which Qwen Code installs it: its manifest is not among files.
func qwenExtensionsOf(files map[string]string) []qwenExtension {
	dirs := map[string]bool{}
	for p := range files {
		if dir, _, below := strings.Cut(strings.TrimPrefix(p, qwenExtensions+"/"), "/"); below && strings.HasPrefix(p, qwenExtensions+"/") {
			dirs[dir] = true
		}
	}
	var out []qwenExtension
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		at := func(name string) string { return path.Join(qwenExtensions, dir, name) }
		e := qwenExtension{dir: dir}
		switch qwenInstallOf(files[at(qwenInstalled)]).Type {
		case "git", "github-release", "npm", "archive-url", qwenLink:
			e.name, e.from = dir, []string{at(qwenInstalled)}
		default:
			e.name = qwenNameOf(files[at(qwenPlugin)], files[at(qwenManifest)])
			for _, name := range []string{qwenPlugin, qwenManifest} {
				if _, there := files[at(name)]; there {
					e.from = append(e.from, at(name))
				}
			}
		}
		if qwenNameable(e.name) { // else Qwen Code loads none from there
			out = append(out, e)
		}
	}
	return out
}

// qwenNameOf is the name an extension's two manifests give it, "" for none: an Agent Plugin's before Qwen Code's own.
func qwenNameOf(plugin, manifest string) string {
	for i, text := range []string{plugin, manifest} {
		var said struct {
			Schema string `json:"$schema"`
			Name   string `json:"name"`
		}
		err := jsonv2.Unmarshal([]byte(strings.TrimPrefix(text, "\uFEFF")), &said, jsontext.AllowDuplicateNames(true))
		if err == nil && (i > 0 || strings.HasPrefix(said.Schema, "https://agent-plugins.org/schemas/")) {
			return said.Name
		}
	}
	return ""
}

// qwenNameable reports whether an extension may have name.
func qwenNameable(name string) bool {
	return name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == ""
}

// qwenRivals is [memoryStore.Rivals]: of the home's extensions that share a name, in whatever case, what names each
// but one, whose other files load nothing without. The box's setup's stays, or else the one whose directory has its
// name, as an install lays them.
func qwenRivals(files map[string]string, fixed func(p string) bool) []string {
	named := map[string][]qwenExtension{}
	for _, e := range qwenExtensionsOf(files) {
		named[strings.ToLower(e.name)] = append(named[strings.ToLower(e.name)], e)
	}
	var out []string
	for _, of := range named {
		rank := func(e qwenExtension) int {
			switch {
			case slices.ContainsFunc(e.from, fixed):
				return 0
			case e.dir == e.name:
				return 1
			}
			return 2
		}
		slices.SortStableFunc(of, func(a, b qwenExtension) int { return cmp.Compare(rank(a), rank(b)) })
		for _, e := range of[1:] {
			out = append(out, slices.DeleteFunc(e.from, fixed)...)
		}
	}
	return out
}

// qwenSaid is the one thing e, an entry of a file of objects, says: of which extension, by the member of its
// object, and the value.
func qwenSaid(e executorkeep.Entry) (name, member string, value any) {
	var file map[string]any
	_ = json.Unmarshal([]byte(e.Text), &file) // the format's own text
	for name, value = range file {
		if object, is := value.(map[string]any); is {
			for member, value = range object {
				return name, member, value
			}
		}
	}
	return name, "", value
}

// qwenSwitchRefused is why no run has e, what the file of switches says of an extension ([layeredFile.Refuses]).
func qwenSwitchRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	name, member, value := qwenSaid(e)
	rules, list := value.([]any)
	switch {
	case !qwenNameable(name):
		return executorkeep.LeftInvalid, "is for a name no extension can have"
	case member != "overrides" || !list || slices.ContainsFunc(rules, func(rule any) bool { _, text := rule.(string); return !text }):
		return executorkeep.LeftInvalid, "is no list of rules, and Qwen Code starts with no other"
	case qwenNamesake(name, executorkeep.QwenExtensionState, in, func(other executorkeep.Entry) string {
		its, _, _ := qwenSaid(other)
		return its
	}):
		return executorkeep.LeftSameName, "is for a name the file has in another case, and Qwen Code starts with no two"
	}
	return "", ""
}

// qwenNamesake reports whether the file an entry for name is of has one for the same name in another case, that stays
// in its place: the box's setup's, or else the first by its letters.
func qwenNamesake(name string, format executorkeep.Format, in layeredIn, named func(executorkeep.Entry) string) bool {
	entries, _ := format.Split(in.files[in.at])
	return slices.ContainsFunc(entries, func(other executorkeep.Entry) bool {
		its := named(other)
		return its != name && strings.EqualFold(its, name) && (in.under(other.Key) || its < name)
	})
}

// qwenDeclaration is the extension e declares, an entry of a directory's file, and what it says of it.
func qwenDeclaration(e executorkeep.Entry) (name string, said map[string]any) {
	var file struct {
		Extensions map[string]any `json:"extensions"`
	}
	_ = json.Unmarshal([]byte(e.Text), &file) // the format's own text
	for name, held := range file.Extensions {
		said, _ = held.(map[string]any)
		return name, said
	}
	return "", nil
}

// qwenDeclarationRefused is why no run has e, a declaration ([layeredFile.Refuses]): each of these Qwen Code reads the
// whole file as broken for (read, 0.35.1's validateWorkspaceExtensionsManifest), or, of a name the home has in
// another case, doesn't start with.
func qwenDeclarationRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	name, said := qwenDeclaration(e)
	switch {
	case !qwenNameable(name):
		return executorkeep.LeftInvalid, "declares a name no extension can have"
	case !qwenDeclares(said):
		return executorkeep.LeftInvalid, "is no declaration Qwen Code reads, and it loads no extension beside one"
	case qwenNamesake(name, executorkeep.QwenWorkExtensions, in, func(other executorkeep.Entry) string {
		its, _ := qwenDeclaration(other)
		return its
	}):
		return executorkeep.LeftSameName, "declares a name the file has in another case, and Qwen Code loads no extension beside both"
	case slices.ContainsFunc(qwenExtensionsOf(in.files), func(its qwenExtension) bool {
		return its.name != name && strings.EqualFold(its.name, name)
	}):
		return executorkeep.LeftSameName, "declares a name an extension of the home has in another case, and Qwen Code starts with no two"
	}
	return "", ""
}

// qwenDeclares reports whether said is a declaration as Qwen Code reads one.
func qwenDeclares(said map[string]any) bool {
	source, _ := said["source"].(map[string]any)
	is := func(held any) bool { text, _ := held.(string); return strings.TrimSpace(text) != "" }
	for _, key := range []string{"registryUrl", "ref", "gitCommit", "releaseTag", "pluginName"} {
		if held, there := source[key]; there && !is(held) {
			return false
		}
	}
	for _, key := range []string{"credentialPersistence", "installId"} {
		if _, there := source[key]; there {
			return false
		}
	}
	if settings, there := said["settings"]; there {
		held, object := settings.(map[string]any)
		for _, value := range held {
			if _, text := value.(string); !text {
				return false
			}
		}
		if !object {
			return false
		}
	}
	enabled, switched := said["enabled"]
	_, boolean := enabled.(bool)
	kind, _ := source["type"].(string)
	return is(said["versionKey"]) && is(source["source"]) && (!switched || boolean) &&
		slices.Contains([]string{"npm", "github-release", "git", "archive-url", "local", qwenLink}, kind) &&
		!qwenSignsIn(source["source"]) && !qwenSignsIn(source["registryUrl"])
}

// qwenSignsIn reports whether address may hold a sign-in to Qwen Code, which refuses one with a name, a password, a
// query or a fragment, but for the `git` of an `ssh:` one. One Go reads as no address, JavaScript may.
func qwenSignsIn(address any) bool {
	text, _ := address.(string)
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Scheme == "" {
		return err != nil && strings.Contains(text, "://")
	}
	_, password := u.User.Password()
	return password || u.User.Username() != "" && (u.Scheme != "ssh" || u.User.Username() != "git") || u.RawQuery != "" || u.Fragment != ""
}
