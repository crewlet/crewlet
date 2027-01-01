package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A PLUGIN THAT DOES NOT COME COSTS A RUN THAT PLUGIN ALONE. As it starts, OpenCode fetches the
// packages its documents' `plugins` name that the box lacks, one after another, and every session
// waits for them all: one of a registry that refuses held a run 74 s, one of a registry that never
// answers over 400 s, and one of an address that drops what it is sent to its time limit (measured
// on 2.3.2 and 2.7.0). So a launch has them fetched by a question of its own ([openCodeLacks]), each
// with one try of ten seconds ([openCodeFetchOnce]); the run's configuration denies those that did
// not come ([openCodeDenied]), which OpenCode then never asks for, and the run's transcript names
// them ([openCodeMissingNotes]). The seat's next run tries them again.

// What npm may fetch for one of the launch's private servers, as its environment says it. NEVER FOR THE
// RUN'S OWN: the commands its model runs and its local MCP servers take that one's environment.
//
// openCodeFetchOnce gives a package one try, which ends where its registry says nothing for ten seconds:
// five such fit into the minute the plugins have ([openCodeStartedWait]). The box's environment may set
// bounds of its own, in either case, as npm reads them; an empty one sets none.
//
// openCodeFetchNone asks no registry: for a question that waits for no package, which one that comes
// meanwhile, or 2.7.0's update of one the box has, would take the answer from
// ([openCodeQuestion.lacks]). What comes by git it does not hold.
const (
	openCodeFetchOnce = `export npm_config_fetch_retries="${npm_config_fetch_retries:-${NPM_CONFIG_FETCH_RETRIES:-0}}"
export npm_config_fetch_timeout="${npm_config_fetch_timeout:-${NPM_CONFIG_FETCH_TIMEOUT:-10000}}"
`
	openCodeFetchNone = `unset NPM_CONFIG_OFFLINE; export npm_config_offline=true
`
)

// openCodeMissing is a plugin the box's documents or folders bring that a run goes without: the
// document that names it, "" for one of a folder's, and why. stops says that OpenCode may not start with it.
type openCodeMissing struct {
	plugin, by, why string
	stops           bool
}

// openCodePackages is every package the plugins of docs name. An entry that is a path names none, nor
// does one that names plugins already there, as OpenCode tells them apart (read in 2.3.2 and 2.7.0):
// a removal, `*`, and one that ends in `.*` or begins with `opencode.`. A blank name is a package's, which
// held every start as one that never comes (measured, both). One that several name is the first one's.
func openCodePackages(docs []openCodePolicyDoc) []openCodeMissing {
	var packages []openCodeMissing
	for _, d := range docs {
		for _, raw := range d.Info.Plugins {
			name, out, err := openCodePluginNamed(raw)
			if err != nil || out || name == "*" || strings.HasSuffix(name, ".*") ||
				strings.HasPrefix(name, "opencode.") || openCodeByPath(name) ||
				slices.ContainsFunc(packages, func(p openCodeMissing) bool { return p.plugin == name }) {
				continue
			}
			packages = append(packages, openCodeMissing{plugin: name, by: d.Path})
		}
	}
	return packages
}

// openCodeByPath reports whether name, of a `plugins` entry, is a path to a plugin's directory.
func openCodeByPath(name string) bool {
	return slices.ContainsFunc([]string{"/", "./", "../", "~", "file://"}, func(start string) bool {
		return strings.HasPrefix(name, start)
	})
}

// openCodeLacks is the packages docs name that the box may not have: those that listed, plugin.list's
// answer where nothing was fetched ([openCodeFetchNone]), does not hold as loaded, nor as the plugin of
// that id, which such an entry names instead. OPENCODE ANSWERS BEFORE IT HAS LOOKED FOR THEM: it starts
// the plugins it finds and lists those, and a moment later all the others at once, as failed (measured
// on 2.3.2 and 2.7.0). So one it lists as failed may be one a registry has. Left out is what docs' own
// policies deny under both names one is judged by ([openCodeUnversioned]), which OpenCode never asks for.
func openCodeLacks(docs []openCodePolicyDoc, listed []openCodePlugin) []openCodeMissing {
	return slices.DeleteFunc(openCodePackages(docs), func(p openCodeMissing) bool {
		_, written := openCodePolicyDenies(docs, "plugin.use", p.plugin)
		_, bare := openCodePolicyDenies(docs, "plugin.use", openCodeUnversioned(p.plugin))
		return written && bare || slices.ContainsFunc(listed, func(there openCodePlugin) bool {
			return there.ID == p.plugin || there.Source.Type == "package" && there.Source.Target == p.plugin && !there.unloaded()
		})
	})
}

// openCodeNowhere is a package no box has, which a question that waits for others names after them
// all: OpenCode tries it last and asks no registry for it, so once the list names it, the others have
// come or failed, and one that is blocked or taken out again, which the list never names, is not
// waited for.
const openCodeNowhere = "file:" + openCodeNowhereAt

const openCodeNowhereAt = "/crewlet/none"

// openCodeFetched is what plugin.list names once OpenCode is done fetching lacking: [openCodeNowhere],
// or, where a policy of docs denies that too, as one that denies every plugin but some does, any of
// lacking themselves, which it allows.
func openCodeFetched(docs []openCodePolicyDoc, lacking []openCodeMissing) []string {
	_, written := openCodePolicyDenies(docs, "plugin.use", openCodeNowhere)
	_, at := openCodePolicyDenies(docs, "plugin.use", openCodeNowhereAt) // what 2.7.0 judges it by
	if !written && !at {
		return []string{openCodeNowhere}
	}
	var names []string
	for _, p := range lacking {
		names = append(names, p.plugin)
	}
	return names
}

// openCodeUnversioned is a package's name as 2.3.2 judges it by a policy: without its version, all that
// follows the last `@`. 2.7.0 takes it as its entry writes it (read in both).
func openCodeUnversioned(name string) string {
	if at := strings.LastIndex(name, "@"); at > 0 {
		return name[:at]
	}
	return name
}

// openCodeDenied is the policies that keep OpenCode from asking for packages, in the run's own
// configuration or a question's, UNDER BOTH NAMES A POLICY IS JUDGED BY ([openCodeUnversioned]), the
// one without a version left alone where a plugin of loaded, which did come, has it too. `*` in one is
// its `?`: a pattern that is as long as the name matches no plugin of the run's own.
func openCodeDenied(packages []openCodeMissing, loaded []openCodePlugin) []openCodePolicyRule {
	var denied []map[string]string
	for _, p := range packages {
		names := []string{p.plugin}
		if bare := openCodeUnversioned(p.plugin); bare != p.plugin && !slices.ContainsFunc(loaded, func(came openCodePlugin) bool {
			return came.State.Status != "failed" && openCodeUnversioned(came.Source.Target) == bare
		}) {
			names = append(names, bare)
		}
		for _, name := range names {
			denied = append(denied, map[string]string{"action": "plugin.use", "resource": strings.ReplaceAll(name, "*", "?"),
				"effect": "deny"})
		}
	}
	return openCodeRunRules("policies", denied...)
}

// openCodeUnloaded is the plugins of listed, plugin.list's answer, that did not load, but for
// OpenCode's own, and those of them it has to ask a registry for again. loads is why, by the
// reference a failed load gives ([openCodeLoads]); a failed setup's is in the answer itself.
func openCodeUnloaded(listed []openCodePlugin, docs []openCodePolicyDoc,
	loads map[string]openCodeLoad) (missing, packages []openCodeMissing) {

	for _, p := range listed {
		if p.Source.Type == "builtin" || p.State.Status != "failed" || p.Source.Target == openCodeNowhere {
			continue
		}
		m := openCodeMissing{plugin: cmpOr(p.Source.Target, p.Source.Path, p.ID), why: cmpOr(loads[p.State.Ref].why, p.State.Error)}
		for _, named := range openCodePackages(docs) {
			if named.plugin == m.plugin {
				m.by = named.by
			}
		}
		missing = append(missing, m)
		if p.Source.Type == "package" && p.unloaded() {
			packages = append(packages, m)
		}
	}
	return missing, packages
}

// openCodeLogHeld is the shell that sets `logged` to how many lines OpenCode's log holds, 0 where there
// is none yet.
const openCodeLogHeld = `logged=$({ wc -l < "` + openCodeLog + `"; } 2> /dev/null || echo 0)`

// openCodeLoggedLoads is the shell that leaves, in the question's own files, what its server logged of
// the plugins it loaded and failed to load: where the list names a failed one, which has a reference
// alone there and its cause in the log, and where the plugins never started, since the log alone then
// says which packages had come. Once the server has ended, which writes out what it still held of the
// log. ITS OWN LINES ARE THOSE PAST THE ONES BEFORE IT ([openCodeLogHeld]), not those since a time: the
// question before may have ended in the same second, with each package failed that it asked no registry
// for.
const openCodeLoggedLoads = `case "$settled$({ tr -d '[:space:]' < "$d/started"; } 2> /dev/null)" in 1* | *'"status":"failed"'*)
  LC_ALL=C awk -v logged="$logged" 'NR > logged + 0 && / (msg="loading plugin"|message="failed to load plugin") /' \
    "` + openCodeLog + `" 2> /dev/null | tail -n 200 > "$d/log"; echo "status log 0" ;; esac
`

// openCodeLoad is what OpenCode logged last of one plugin: that it began to load, which a package does
// once it has come, or that it failed, and why.
type openCodeLoad struct {
	failed bool
	why    string
}

// openCodeLogField is one field of a line of OpenCode's log: its value bare, or a JSON string where it
// holds a blank, a quote, a `=` or a `\`.
var openCodeLogField = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`([\w.]+)=("(?:[^"\\]|\\.)*"|\S*)`)
})

// openCodeLoads is what log's lines say of each plugin, by what its entry names it, and of each failed
// load by its reference too.
func openCodeLoads(log []byte) map[string]openCodeLoad {
	loads := map[string]openCodeLoad{}
	for line := range bytes.Lines(log) {
		said := map[string]string{}
		for _, field := range openCodeLogField().FindAllSubmatch(line, -1) {
			value := string(field[2])
			_ = json.Unmarshal(field[2], &value)
			said[string(field[1])] = value
		}
		load := openCodeLoad{failed: said["target"] != "", why: said["cause"]}
		for _, name := range []string{cmpOr(said["target"], said["id"]), said["ref"]} {
			if name != "" {
				loads[name] = load
			}
		}
	}
	return loads
}

// openCodeCause is what a person is told of a cause as OpenCode logs it, its own wrapping, what it says
// twice and where in the plugin it arose left off:
// `Cause([Fail(NpmInstallFailedError: <what it says> (cause: <the same>))])`.
func openCodeCause(cause string) string {
	said := cause
	for _, wrapped := range []string{"Cause([Fail(", "Cause([Die("} {
		if rest, is := strings.CutPrefix(cause, wrapped); is {
			said = strings.TrimSuffix(rest, ")])")
		}
	}
	said, _, _ = strings.Cut(said, " (cause: ")
	said, _, _ = strings.Cut(said, "\n    at ")
	if kind, rest, is := strings.Cut(said, ": "); is && strings.HasSuffix(kind, "Error") && !strings.ContainsAny(kind, " (") {
		return rest
	}
	return said
}

// openCodeMissingNotes are what a run's transcript says of the plugins it goes without.
func openCodeMissingNotes(missing []openCodeMissing) []string {
	var those missingPlugins
	for _, m := range missing {
		c := pluginCause{which: "one of this box's own", why: pluginWords(openCodeCause(m.why))}
		if m.by != "" {
			c.which = switchedOnBy(m.by)
		}
		name := m.plugin
		if strings.TrimSpace(name) == "" {
			name = strconv.Quote(name) // an entry that names none
		}
		those.add(name, c)
	}
	return fewPluginNotes(those.notes("plugin", func(_ int, why string) string { return "did not load: " + why }))
}

// openCodePluginsEvent is the type of the line a run's script puts first in its stream where the run
// goes without a plugin: those notes. Never printed by OpenCode, as [openCodeUsageEvent].
const openCodePluginsEvent = "crewlet.plugins"

// writeOpenCodeMissing leaves that line for the run's script.
func writeOpenCodeMissing(ctx context.Context, box sandbox.Sandbox, paths Paths, missing []openCodeMissing) error {
	notes := openCodeMissingNotes(missing)
	if len(notes) == 0 {
		return nil
	}
	line, err := json.Marshal(map[string]any{"type": openCodePluginsEvent, "notes": notes})
	if err == nil {
		err = box.WriteFile(ctx, paths.OpenCodePlugins(), append(line, '\n'))
	}
	if err != nil {
		return fmt.Errorf("executor: writing which of the box's plugins OpenCode did not load: %w", err)
	}
	return nil
}
