package executor_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// settingsWaits is what a stand-in harness does once it starts, $f its settings file: it keeps the
// file as it found it, says it is at work, and ends once told to.
const settingsWaits = `
if [ ! -e "$HOME/seen" ]; then
  cp "$f" "$HOME/seen.new"; mv "$HOME/seen.new" "$HOME/seen"; echo "$$" > "$HOME/pid.new"; mv "$HOME/pid.new" "$HOME/pid"
  until [ -e "$HOME/go" ]; do sleep 0.05; done
fi
`

// settingsHarness is one harness whose settings file in the home a run has entries in.
type settingsHarness struct {
	box       func(t *testing.T) (*executor.Runner, sandbox.Sandbox)
	file      func(executor.Paths) string
	own       string
	servers   string // the key its servers stand under, "" for none in this file
	displaces bool   // the run's server takes the place of the person's of that name
	toml      bool
	helper    func(executor.Paths) string
	brings    []string // a switch the launch sets where the person has none
	appends   []string // the text the launch adds its own to
	lists     []string // the list it adds its own to
}

// standsIn is a box with runner installed and the stand-ins in its place.
func standsIn(runner func() *executor.Runner, standIns map[string]string) func(*testing.T) (*executor.Runner, sandbox.Sandbox) {
	return func(t *testing.T) (*executor.Runner, sandbox.Sandbox) { return standInBox(t, runner(), standIns) }
}

const ownTOML = "# mine\nmodel = \"own-value\" # pinned\nspare = \"s\"\ndeveloper_instructions = \"Mine.\"\n\n[mcp_servers.home]\ncommand = \"home-mcp\"\n"

// copilotSaves writes the home's settings anew as Copilot does as it starts: its values as they
// stand and one of its own, without the comments (1.0.129).
const copilotSaves = `python3 -c '
import json, re, sys
try:
    with open(sys.argv[1]) as f: text = "".join(l for l in f if not l.startswith("//"))
except FileNotFoundError: text = ""
now = json.loads(re.sub(r",(\s*})", r"\1", text).strip() or "{}")
now["experimental"] = True
with open(sys.argv[1], "w") as f: json.dump(now, f, indent=2)
' "$COPILOT_HOME/settings.json"
`

// settingsHarnesses is every harness holding a settings file, as its release writes the file
// itself where it does: Muse Code as the launch wires it ([museFront]), Copilot the file anew ([copilotSaves]).
var settingsHarnesses = map[string]settingsHarness{
	"codex": {
		box: func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			runner, box, _ := codexBox(t, "0.171.0")
			codex := executor.PathsFor(box).BinDir() + "/codex"
			if err := os.Rename(codex, codex+"-real"); err != nil {
				t.Fatal(err)
			}
			writeBoxStandIn(t, box, codex, "#!/bin/sh\nif [ \"$1\" = exec ]; then f=$CODEX_HOME/config.toml"+settingsWaits+
				"fi\nexec \""+codex+"-real\" \"$@\"\n")
			return runner, box
		},
		file: executor.Paths.CodexLiveConfig, own: ownTOML, servers: "mcp_servers", displaces: true, toml: true,
		helper: executor.Paths.CodexNoteHelper, brings: []string{"analytics", "enabled"}, appends: []string{"developer_instructions"},
		lists: []string{"shell_environment_policy", "exclude"},
	},
	"grok": {
		box: standsIn(executor.NewGrok, map[string]string{"grok": "#!/bin/sh\ncase \"$1\" in --version) " +
			"echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;; inspect) exit 1;; esac\n" +
			"f=$HOME/.grok/config.toml" + settingsWaits + observedRun}),
		file: executor.Paths.GrokConfig, own: strings.Replace(ownTOML, "developer_instructions = \"Mine.\"\n", "", 1), servers: "mcp_servers", toml: true,
		helper: executor.Paths.GrokNoteHelper, brings: []string{"memory_v2", "enabled"}, lists: []string{"paths", "extra_rule_dirs"},
	},
	"kimi-code": {
		box: standsIn(executor.NewKimi, map[string]string{
			"kimi": "#!/bin/sh\ncase \"$1\" in --version) echo 2.7.2; exit 0;; esac\nexit 1\n",
			"node": "#!/bin/sh\nf=$KIMI_CODE_HOME/mcp.json" + settingsWaits}),
		file: executor.Paths.KimiMCPConfig, servers: "mcpServers", displaces: true, helper: executor.Paths.KimiNoteHelper,
		own: "{\"model\": \"own-value\", \"spare\": \"s\",\n\n  \"mcpServers\":{\"home\":{\"command\":\"home-mcp\"}}}\n",
	},
	"muse-code": {
		box: standsIn(executor.NewMuse, map[string]string{"muse": "#!/bin/sh\nf=$HOME/.config/muse/settings.json\n" +
			"case \"$1\" in --version) echo 'Muse Code 1.5.5 (1.5.5-R1.1)'; exit 0;; exec) ;; *) exit 0;; esac" + settingsWaits}),
		file: executor.Paths.MuseSettings, servers: "mcpServers", helper: executor.Paths.MuseNoteHelper, appends: []string{"run", "system_prompt_append"},
		own: "{\"schema_version\":1,\n\n  \"model\": \"own-value\", \"spare\": \"s\", \"run\": {\"system_prompt_append\": \"Mine.\"}, \"zeta\": 1,\n  \"mcpServers\": {\"home\": {\"command\": \"home-mcp\", \"required\": true}}}\n",
	},
	"copilot": {
		box: standsIn(executor.NewCopilot, map[string]string{"copilot": "#!/bin/sh\n" +
			"case \" $* \" in *\" config --list --json\"*) while [ \"$1\" != config ]; do shift; done;; esac\n" +
			"case \"$1\" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; config) [ \"$3\" != --json ] || " +
			"if [ -z \"$4\" ] && [ -s \"$COPILOT_HOME/settings.json\" ]; then grep -v '^//' \"$COPILOT_HOME/settings.json\"; else echo '{}'; fi; exit 0;; esac\n" +
			"f=$COPILOT_HOME/settings.json\nif [ ! -e \"$HOME/seen\" ]; then " + copilotSaves + "[ -s \"$f\" ] || exit 1; fi" + settingsWaits}),
		file: executor.Paths.CopilotSettings, helper: executor.Paths.CopilotNoteHelper, own: "// mine\n{\"model\": \"own-value\", \"spare\": \"s\"}\n",
	},
}

// tree is the values of raw, a settings file, nil for one that does not read.
func (h settingsHarness) tree(raw string) map[string]any {
	var tree map[string]any
	if h.toml {
		if _, err := toml.Decode(raw, &tree); err != nil {
			return nil
		}
		return tree
	}
	var lines []string
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "//") {
			lines = append(lines, line)
		}
	}
	if json.Unmarshal([]byte(strings.Join(lines, "\n")), &tree) != nil {
		return nil
	}
	return tree
}

// text is tree as a program writes the file anew, laid out as no launch does.
func (h settingsHarness) text(t *testing.T, tree map[string]any) string {
	t.Helper()
	var out bytes.Buffer
	if h.toml {
		if err := toml.NewEncoder(&out).Encode(tree); err != nil {
			t.Fatal(err)
		}
		return "\n" + out.String()
	}
	raw, err := json.MarshalIndent(tree, "", "    ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

// server is an entry of tree's servers, made where there is none.
func (h settingsHarness) server(tree map[string]any, name string) map[string]any {
	all, ok := tree[h.servers].(map[string]any)
	if !ok {
		all = map[string]any{}
		tree[h.servers] = all
	}
	one, ok := all[name].(map[string]any)
	if !ok {
		one = map[string]any{}
		all[name] = one
	}
	return one
}

// ours is the name of the run's server in tree, by the address it has.
func (h settingsHarness) ours(t *testing.T, tree map[string]any) string {
	t.Helper()
	all, _ := tree[h.servers].(map[string]any)
	for name, one := range all {
		if s, ok := one.(map[string]any); ok && strings.HasPrefix(fmt.Sprint(s["url"]), settingsServer) {
			return name
		}
	}
	t.Fatalf("the harness started with no server of the run's: %v", tree)
	return ""
}

// tableAt is the table of tree the last name of path stands in, made where there is none, and that name.
func tableAt(tree map[string]any, path []string) (map[string]any, string) {
	for _, name := range path[:len(path)-1] {
		into, ok := tree[name].(map[string]any)
		if !ok {
			into = map[string]any{}
			tree[name] = into
		}
		tree = into
	}
	return tree, path[len(path)-1]
}

// settingsChange changes the values of a harness's file; ours is the name of the run's server, "" in
// a file without one.
type settingsChange func(h settingsHarness, tree map[string]any, ours string)

// settingsCase is a change made to the file while a run holds it, and what the file is after it:
// the person's own with stays done to it, or with nothing done.
type settingsCase struct {
	in        func(h settingsHarness) bool // the harnesses it is for, nil for every one
	each      bool                         // what it shows differs with the harness, so each has it
	displaced bool                         // the person has a server the run's takes the place of
	edit      settingsChange
	stays     settingsChange
	left      func(raw string) string // what a save cut short leaves of the file, in place
	gone      bool                    // the file is deleted, and stays so
	noHelper  bool                    // the box's note helper is gone by the end
	// over has the file a link to one elsewhere in the home, the change saved over that link, and end
	// is one made before it in the file the link leads to.
	over   bool
	end    settingsChange
	kept   bool // what stood there is kept beside the file
	beside bool // the file the link leads to is kept beside itself as it stood
	said   bool // the end says it, naming the file
}

func hasServers(h settingsHarness) bool { return h.servers != "" }

func displaces(h settingsHarness) bool { return h.displaces }

// both is a case of a change that stays as it was made.
func both(in func(settingsHarness) bool, change settingsChange) settingsCase {
	return settingsCase{in: in, edit: change, stays: change}
}

// onEach is c for each harness it is for.
func onEach(c settingsCase) settingsCase {
	c.each = true
	return c
}

// numberInTOML is where a number of more than one digit stands.
var numberInTOML = regexp.MustCompile(` = [1-9][0-9]`)

var settingsCases = map[string]settingsCase{
	"nothing":            {each: true},
	"the same laid anew": {each: true, edit: func(settingsHarness, map[string]any, string) {}},
	"a value changed":    onEach(both(nil, func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" })),
	"a key added":        both(nil, func(_ settingsHarness, m map[string]any, _ string) { m["added"] = "a" }),
	"a key removed":      both(nil, func(_ settingsHarness, m map[string]any, _ string) { delete(m, "spare") }),
	"a server added": both(hasServers, func(h settingsHarness, m map[string]any, _ string) {
		h.server(m, "extra")["command"] = "extra-mcp"
	}),
	"the file deleted": {gone: true, said: true},
	"a value changed, saved over a link": {over: true,
		edit:  func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" },
		stays: func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" }},
	"a value changed, saved over a link, and another where it leads": {over: true, said: true, // the save lacks the other
		end:  func(_ settingsHarness, m map[string]any, _ string) { m["added"] = "a" },
		edit: func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" },
		stays: func(_ settingsHarness, m map[string]any, _ string) {
			m["added"], m["model"] = "a", "new-value"
		}},
	"a value changed, saved over a link, and otherwise where it leads": {over: true, said: true, beside: true,
		end:   func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "where-it-leads" },
		edit:  func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" },
		stays: func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" }},
	"the run's server edited, saved over a link": {in: hasServers, over: true, said: true,
		edit: func(h settingsHarness, m map[string]any, ours string) { h.server(m, ours)["note"] = "edited" }},
	"cut short, saved over a link":  {over: true, kept: true, said: true, left: func(raw string) string { return raw[:len(raw)-len(raw)/3] }},
	"the file cut short":            {left: func(raw string) string { return raw[:len(raw)-len(raw)/3] }, kept: true, said: true},
	"the file left empty":           {left: func(string) string { return "" }, said: true},
	"the file left with a line end": {left: func(string) string { return "\n" }, said: true},
	"the file cut within a number": {in: func(h settingsHarness) bool { return h.toml }, kept: true, said: true,
		left: func(raw string) string { return raw[:numberInTOML.FindStringIndex(raw)[1]-1] }},
	"a value changed, the helper gone": {noHelper: true, said: true,
		edit: func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "new-value" }},
	"the run's server edited": {in: hasServers, each: true, said: true,
		edit: func(h settingsHarness, m map[string]any, ours string) { h.server(m, ours)["note"] = "edited" }},
	"the run's server under another name too": {in: hasServers, each: true, said: true,
		edit: func(h settingsHarness, m map[string]any, ours string) {
			mine := h.server(m, "mine")
			maps.Copy(mine, h.server(m, ours))
			mine["note"] = "mine"
		}},
	"the run's server removed": {in: hasServers, each: true, edit: settingsHarness.remove},
	"the run's server removed, the person's displaced": {in: displaces, displaced: true, said: true,
		edit: settingsHarness.remove},
	"the run's server replaced":              onEach(both(hasServers, settingsHarness.replace)),
	"nothing, the person's server displaced": {in: displaces, displaced: true},
	"the run's server edited, the person's displaced": {in: displaces, displaced: true, said: true,
		edit: func(h settingsHarness, m map[string]any, ours string) { h.server(m, ours)["note"] = "edited" }},
	"the run's server replaced, the person's displaced": {in: displaces, displaced: true,
		edit: settingsHarness.replace, stays: settingsHarness.replace},
	"a switch the run brought set otherwise": onEach(both(func(h settingsHarness) bool { return h.brings != nil },
		func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.brings)
			was, _ := table[name].(bool)
			table[name] = !was && h.brings[0] == "analytics"
		})),
	"text beside the run's": {in: func(h settingsHarness) bool { return h.appends != nil }, each: true,
		edit: func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.appends)
			table[name] = fmt.Sprint(table[name]) + "\n\nAdded."
		},
		stays: func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.appends)
			table[name] = "Mine.\n\nAdded."
		}},
	"text edited inside the run's": {in: func(h settingsHarness) bool { return h.appends != nil }, each: true, said: true,
		edit: func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.appends)
			table[name] = strings.Replace(fmt.Sprint(table[name]), "SEAT", "SEAT, edited", 1)
		}},
	// Known by the run's words then, no longer by the two lines around them.
	"text edited inside the run's, its last line gone": {in: func(h settingsHarness) bool { return h.appends != nil }, each: true, said: true,
		edit: func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.appends)
			table[name] = strings.NewReplacer("SEAT", "SEAT, edited", "\n</crewlet-seat-instructions>", "").Replace(fmt.Sprint(table[name]))
		}},
	"a list the run added to": onEach(both(func(h settingsHarness) bool { return h.lists != nil },
		func(h settingsHarness, m map[string]any, _ string) {
			table, name := tableAt(m, h.lists)
			list, _ := table[name].([]any)
			table[name] = append(list, "/srv/added")
		})),
	"trust for a path of the run": {each: true, edit: func(_ settingsHarness, m map[string]any, _ string) {
		m["trustedFolders"] = []any{"RUNHOME/workspace/x"}
	}},
	"trust for another path": both(nil, func(_ settingsHarness, m map[string]any, _ string) {
		m["trustedFolders"] = []any{"/srv/elsewhere"}
	}),
}

// replace makes the server name of tree another program's.
func (h settingsHarness) replace(tree map[string]any, name string) {
	s := h.server(tree, name)
	clear(s)
	s["command"] = "replaced-mcp"
}

// remove takes the server name out of tree.
func (h settingsHarness) remove(tree map[string]any, name string) {
	all, _ := tree[h.servers].(map[string]any)
	delete(all, name)
}

// apply makes c's change to file as a program does that saves by a rename, or in place where the save
// is cut short, and answers the text it left and the name of the run's server in it.
func (h settingsHarness) apply(t *testing.T, c settingsCase, file, runHome string) (left, ours string) {
	t.Helper()
	raw := hostFile(t, file)
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	if c.end != nil {
		tree := h.tree(raw)
		c.end(h, tree, "")
		if err = os.WriteFile(real, []byte(h.text(t, tree)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if c.over {
		if err = errors.Join(os.WriteFile(file+".tmp", []byte(raw), 0o600), os.Rename(file+".tmp", file)); err != nil {
			t.Fatal(err)
		}
		real = file
	}
	var next string
	switch {
	case c.gone:
		if err = os.Remove(real); err != nil {
			t.Fatal(err)
		}
		return "", ""
	case c.left != nil:
		next = c.left(raw)
		if err = os.WriteFile(real, []byte(next), 0o600); err != nil {
			t.Fatal(err)
		}
		return next, ""
	case c.edit != nil:
		tree := h.tree(raw)
		if tree == nil {
			t.Fatalf("the file as the harness has it does not read: %q", raw)
		}
		if h.servers != "" {
			ours = h.ours(t, tree)
		}
		c.edit(h, tree, ours)
		next = strings.ReplaceAll(h.text(t, tree), "RUNHOME", runHome)
	default:
		return raw, ""
	}
	if next == raw {
		t.Fatalf("the change left every byte as it was, so this case shows nothing: %q", raw)
	}
	if err = errors.Join(os.WriteFile(real+".tmp", []byte(next), 0o600), os.Rename(real+".tmp", real)); err != nil {
		t.Fatal(err)
	}
	return next, ours
}

// owns is the person's own file in c.
func (h settingsHarness) owns(c settingsCase) string {
	if !c.displaced {
		return h.own
	}
	if h.toml {
		return h.own + "\n[mcp_servers.crewlet]\ncommand = \"my-own-mcp\"\n"
	}
	return strings.Replace(h.own, "\"home\":", "\"crewlet\":{\"command\":\"my-own-mcp\"},\"home\":", 1)
}

// isAfter fails where file is not own as c leaves it: own's bytes where nothing stays, and else
// its values with what stays, its comments with them; ours the name the run's server had.
func (h settingsHarness) isAfter(t *testing.T, c settingsCase, own, ours, file string) {
	t.Helper()
	raw, err := os.ReadFile(file)
	got := string(raw)
	switch {
	case c.gone:
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the deleted file is there again (%v): %q", err, got)
		}
		return
	case err != nil:
		t.Fatal(err)
	case c.stays == nil:
		if got != own {
			t.Errorf("after the run the file reads\n%q\nwant the person's own\n%q", got, own)
		}
		return
	}
	want := h.tree(own)
	c.stays(h, want, ours)
	if tree := h.tree(got); !reflect.DeepEqual(tree, want) {
		t.Errorf("after the run the file reads\n%q\nwant the values %v", got, want)
	}
	for _, comment := range []string{"# mine\n", " # pinned\n", "// mine\n"} {
		if strings.Contains(own, comment) && !strings.Contains(got, comment) {
			t.Errorf("the person's comment %q is gone from %q", comment, got)
		}
	}
}

// settingsServer is the address of the run's server.
const settingsServer = "http://127.0.0.1:9/mcp/run-token"

// settingsRequest is a run with a server at url and a system prompt of its own.
func settingsRequest(url string) sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "go", System: "SEAT", MCPServers: map[string]sandbox.MCPServer{"crewlet": {
		Transport: sandbox.TransportHTTP, URL: url, AlwaysLoaded: true}}}
}

// killRun kills the job in box whole, as nothing it runs can answer.
func killRun(t *testing.T, box sandbox.Sandbox) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(boxFile(t, box, box.Home()+"/pid")))
	if err != nil {
		t.Fatal(err)
	}
	group, err := syscall.Getpgid(pid)
	if err != nil || group == syscall.Getpgrp() {
		t.Fatalf("no group of its own (%d, %v)", group, err)
	}
	if err = syscall.Kill(-group, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// WHAT IS CHANGED IN A SETTINGS FILE WHILE A RUN HOLDS IT IS THERE AFTER THE RUN, AND NOTHING OF THE
// RUN'S IS, however the run ends and on whichever side of a kill the change came; unchanged, the
// person's bytes are back. The run's server goes though it was edited, which is said, and what somebody
// put in its place stays. A save cut short is nobody's removal of the rest. One over the link the file
// was goes into the file it leads to, before what was made there in the same entry, which is said.
// What the shared script and note helper alone decide is shown on one file in TOML and one in JSON,
// after a kill on the latter.
//
// Mutations, each red: give the held copy back always; make a deleted file again; take an empty file,
// or a number cut short, for the person's; keep the run's edited server, or one under another name;
// bring the displaced one back over a replacement; keep trust for a path of the run; say nothing.
func TestAChangeToASettingsFileDuringARunStays(t *testing.T) {
	// Not parallel itself, for the engine's log, which its cases share.
	var logs settingsLog
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	for name, h := range settingsHarnesses {
		for title, c := range settingsCases {
			if c.in != nil && !c.in(h) || !c.each && name != "codex" && name != "kimi-code" {
				continue
			}
			ends := []string{"ends", "changed, then killed", "killed, then changed"}
			switch {
			case title == "a value changed":
			case name == "kimi-code":
				ends = ends[:2]
			default:
				ends = ends[:1]
			}
			for _, end := range ends {
				t.Run(name+"/"+title+"/"+end, func(t *testing.T) {
					t.Parallel()
					runner, box := h.box(t)
					p, own := executor.PathsFor(box), h.owns(c)
					file := h.file(p)
					const elsewhere = "dotfiles/settings"
					if c.over {
						plantFile(t, box.Home()+"/"+elsewhere, own)
						if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.Symlink(box.Home()+"/"+elsewhere, file)); err != nil {
							t.Fatal(err)
						}
					} else {
						plantFile(t, file, own)
					}
					if err := os.Chmod(file, 0o644); err != nil { //nolint:gosec // as a person has it
						t.Fatal(err)
					}
					handle, err := runner.Start(t.Context(), box, settingsRequest(settingsServer))
					if err != nil {
						t.Fatalf("Start: %v", err)
					}
					boxFileAppears(t, box, box.Home()+"/pid", "the stand-in to be at work")
					if seen := h.tree(boxFile(t, box, box.Home()+"/seen")); hasServers(h) &&
						!reflect.DeepEqual(h.server(seen, "home"), h.server(h.tree(own), "home")) || seen["spare"] != "s" || seen["zeta"] != h.tree(own)["zeta"] {
						t.Errorf("the harness started on %v, want the person's own %v in it", seen, h.tree(own))
					}
					if c.noHelper {
						if err = os.Remove(h.helper(p)); err != nil {
							t.Fatal(err)
						}
					}
					left, ours, launched := "", "", len(logs.of(box))
					if end != "killed, then changed" {
						left, ours = h.apply(t, c, file, box.Home())
					}
					if end == "ends" {
						plantFile(t, box.Home()+"/go", "x")
					} else {
						killRun(t, box)
					}
					awaitOver(t, runner, box, handle, time.Minute, "it ends at once or is ended")
					if end == "killed, then changed" {
						left, ours = h.apply(t, c, file, box.Home())
					}
					if end != "ends" {
						if _, err = runner.ClearArtifacts(t.Context(), box); err != nil {
							t.Fatalf("the next run's clear: %v", err)
						}
					}
					h.isAfter(t, c, own, ours, file)
					if title == "nothing" {
						if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o644 {
							t.Errorf("the file is %v after the run (%v), want it open as it was", info, err)
						}
					}
					if to, _ := os.Readlink(file); c.over && to != box.Home()+"/"+elsewhere {
						t.Errorf("the path leads to %q, want it the link again", to)
					}
					said := strings.Join(logs.of(box)[launched:], "")
					if end == "ends" {
						said = boxFile(t, box, p.Err())
					}
					if names := strings.Contains(said, file); names != c.said {
						t.Errorf("the end names the file: %t, want %t; it said %q", names, c.said, said)
					}
					if strings.Contains(said, "run-token") {
						t.Errorf("the end says the run's address: %q", said)
					}
					kept, err := filepath.Glob(file + ".crewlet-kept-*")
					if err != nil || len(kept) > 1 || (len(kept) == 1) != c.kept {
						t.Fatalf("kept beside the file: %q (%v), want it %t", kept, err, c.kept)
					}
					// THE LINKED FILE HAS ONE BESIDE IT only where a change somebody made is not in it.
					if beside, err := filepath.Glob(box.Home() + "/" + elsewhere + ".crewlet-kept-*"); err != nil || (len(beside) == 1) != c.beside || len(beside) > 1 {
						t.Errorf("kept beside the linked file: %q (%v), want it %t", beside, err, c.beside)
					}
					if c.kept {
						if text := hostFile(t, kept[0]); strings.Contains(text, "run-token") || len(text) < len(left)/2 {
							t.Errorf("the kept file holds %q of %q, want it all but what is the run's", text, left)
						}
					}
				})
			}
		}
	}
}

// settingsLog is the engine's log, written by every case at once.
type settingsLog struct {
	mu  sync.Mutex
	out strings.Builder
}

func (l *settingsLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

// of is what the log has of box's home files.
func (l *settingsLog) of(box sandbox.Sandbox) (lines []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.out.String()) {
		if strings.Contains(line, "executor_home_hold_said") && strings.Contains(line, box.Home()) {
			lines = append(lines, line)
		}
	}
	return lines
}

// EACH OF TWO RUNS ON ONE SETTINGS FILE TAKES OUT ITS OWN ENTRIES ALONE, and what somebody changed
// there stays: made between the two launches, while both work or between their ends, whichever ends
// first, and with that one killed. The server of the run that ended first goes with the last one too,
// which never wrote it. The order is the shared script's, so one harness has every one of them.
//
// Mutations, each red: start the second run from the shared copy; take the file as one's own
// launch left it for the other's; give the file back while the other run lives; keep the copy as it was
// before the first launch past the second's.
func TestAChangeToASettingsFileTwoRunsHoldStays(t *testing.T) {
	t.Parallel()
	for name, h := range settingsHarnesses {
		for _, title := range []string{"a value changed", "a key removed", "a server added"} {
			c := settingsCases[title]
			if c.in != nil && !c.in(h) {
				continue
			}
			for _, when := range []string{"between the launches", "both at work", "between the ends"} {
				for _, first := range []int{0, 1} {
					for _, killed := range []bool{false, true} {
						if name != "kimi-code" && (title != "a value changed" || when != "both at work" || first != 0) {
							continue
						}
						t.Run(fmt.Sprintf("%s/%s, %s/run %d ends first, killed %t", name, title, when, first+1, killed), func(t *testing.T) {
							t.Parallel()
							target := filepath.Join(t.TempDir(), "dotfiles", "settings")
							plantFile(t, target, h.own)
							var runners [2]*executor.Runner
							var boxes [2]sandbox.Sandbox
							var handles [2]sandbox.RunHandle
							change := func(at string) {
								if at == when {
									h.apply(t, c, target, "")
								}
							}
							for i := range boxes {
								runners[i], boxes[i] = h.box(t)
								file := h.file(executor.PathsFor(boxes[i]))
								if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.Symlink(target, file)); err != nil {
									t.Fatal(err)
								}
								var err error
								if handles[i], err = runners[i].Start(t.Context(), boxes[i], settingsRequest(settingsServer+strconv.Itoa(i))); err != nil {
									t.Fatalf("run %d's launch: %v", i+1, err)
								}
								boxFileAppears(t, boxes[i], boxes[i].Home()+"/pid", "the stand-in to be at work")
								change([]string{"between the launches", "both at work"}[i])
							}
							for n, i := range []int{first, 1 - first} {
								if killed && n == 0 {
									killRun(t, boxes[i])
								} else {
									plantFile(t, boxes[i].Home()+"/go", "x")
								}
								awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "it ends at once or is ended")
								if killed && n == 0 {
									if _, err := runners[i].ClearArtifacts(t.Context(), boxes[i]); err != nil {
										t.Fatalf("the clear of the killed run: %v", err)
									}
								}
								if n == 0 {
									change("between the ends")
								}
							}
							h.isAfter(t, c, h.own, "", target)
							if left, err := filepath.Glob(target + "?*"); err != nil || len(left) != 0 {
								t.Errorf("beside the file are left %q (%v)", left, err)
							}
						})
					}
				}
			}
		}
	}
}

// WHAT A LAUNCH WROTE IS ITS RUN'S IN WHICHEVER FILE IT TURNS UP, and however many launches came since: an editor
// open since before one saves an earlier one's text, and the file they lead to is moved over one of the
// links. No run's server stays in any of the files, and what the person changed does.
//
// Mutations, each red: hold a text to its place's launch alone; record the last launch alone; leave the
// records behind as the file is moved over a link.
func TestATextOfAnEarlierLaunchLeavesNothingOfItsRun(t *testing.T) {
	t.Parallel()
	for name, h := range settingsHarnesses {
		for _, title := range []string{"nothing", "a value changed"} {
			c := settingsCases[title]
			for _, how := range []string{"saved from the first's", "saved from the second's", "moved over the first's link", "moved over the first's link, one saved there before"} {
				runs, orders := 2, [][]int{{0, 1}, {1, 0}}
				if how == "saved from the second's" {
					runs, orders = 3, [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}}
				}
				for _, order := range orders {
					if name != "kimi-code" && name != "codex" && (title == "nothing" || order[0] != 0) {
						continue
					}
					t.Run(fmt.Sprintf("%s/%s, %s/ending %v", name, title, how, order), func(t *testing.T) {
						t.Parallel()
						target := filepath.Join(t.TempDir(), "dotfiles", "settings")
						plantFile(t, target, h.own)
						runners, boxes := make([]*executor.Runner, runs), make([]sandbox.Sandbox, runs)
						handles, files, wrote := make([]sandbox.RunHandle, runs), make([]string, runs), make([]string, runs)
						for i := range boxes {
							runners[i], boxes[i] = h.box(t)
							files[i] = h.file(executor.PathsFor(boxes[i]))
							if err := errors.Join(os.MkdirAll(filepath.Dir(files[i]), 0o700), os.Symlink(target, files[i])); err != nil {
								t.Fatal(err)
							}
							if i == 1 && strings.HasSuffix(how, "before") {
								over := settingsCases["a value changed, saved over a link"]
								h.apply(t, over, files[0], "")
							}
							var err error
							if handles[i], err = runners[i].Start(t.Context(), boxes[i], settingsRequest(settingsServer+strconv.Itoa(i))); err != nil {
								t.Fatalf("run %d's launch: %v", i+1, err)
							}
							boxFileAppears(t, boxes[i], boxes[i].Home()+"/pid", "the stand-in to be at work")
							wrote[i] = hostFile(t, target)
						}
						at := target
						switch how {
						case "saved from the first's":
							plantFile(t, target, wrote[0])
						case "saved from the second's":
							plantFile(t, target, wrote[1])
						default:
							at = files[0]
							if err := os.Rename(target, at); err != nil {
								t.Fatal(err)
							}
						}
						h.apply(t, c, at, "")
						for _, i := range order {
							plantFile(t, boxes[i].Home()+"/go", "x")
							awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "it ends at once")
						}
						h.isAfter(t, c, h.own, "", at)
						for _, file := range append(files, target) {
							if text, err := os.ReadFile(file); err == nil && strings.Contains(string(text), settingsServer) {
								t.Errorf("%s still holds a run's server: %q", file, text)
							}
							if left, err := filepath.Glob(file + "?*"); err != nil || len(left) != 0 {
								t.Errorf("beside the file are left %q (%v)", left, err)
							}
						}
					})
				}
			}
		}
	}
}

// A CHANGE MADE BETWEEN TWO LAUNCHES OUTLASTS BOTH RUNS, made in the file or saved over the first's link to it,
// whichever ends first: with the file moved over the second's link since, and with a text of the first
// launch's, which never held it, saved over what the second wrote.
//
// Mutations, each red: hold a text to its place's launch alone; leave the records behind as the file is
// moved over a link.
func TestAChangeBetweenTwoLaunchesOutlastsBothRuns(t *testing.T) {
	t.Parallel()
	for name, h := range settingsHarnesses {
		for _, title := range []string{"a value changed", "a value changed, saved over a link"} {
			c := settingsCases[title]
			for _, since := range []string{"nothing", "moved over the second's link", "the first's text saved"} {
				for _, order := range [][]int{{0, 1}, {1, 0}} {
					if name != "kimi-code" && (since == "nothing" || order[0] != 0) {
						continue
					}
					if name == "copilot" && since == "the first's text saved" {
						continue // its launch leaves nothing in the file to tell a text by, so that one counts as saved
					}
					t.Run(fmt.Sprintf("%s/%s/%s since/ending %v", name, title, since, order), func(t *testing.T) {
						t.Parallel()
						target := filepath.Join(t.TempDir(), "dotfiles", "settings")
						plantFile(t, target, h.own)
						var runners [2]*executor.Runner
						var boxes [2]sandbox.Sandbox
						var handles [2]sandbox.RunHandle
						var files, wrote [2]string
						for i := range boxes {
							runners[i], boxes[i] = h.box(t)
							files[i] = h.file(executor.PathsFor(boxes[i]))
							if err := errors.Join(os.MkdirAll(filepath.Dir(files[i]), 0o700), os.Symlink(target, files[i])); err != nil {
								t.Fatal(err)
							}
							if i == 1 {
								h.apply(t, c, files[0], "")
							}
							var err error
							if handles[i], err = runners[i].Start(t.Context(), boxes[i], settingsRequest(settingsServer+strconv.Itoa(i))); err != nil {
								t.Fatalf("run %d's launch: %v", i+1, err)
							}
							boxFileAppears(t, boxes[i], boxes[i].Home()+"/pid", "the stand-in to be at work")
							wrote[i] = hostFile(t, target)
						}
						at := target
						switch since {
						case "the first's text saved":
							plantFile(t, target, wrote[0])
						case "moved over the second's link":
							at = files[1]
							if err := os.Rename(target, at); err != nil {
								t.Fatal(err)
							}
						}
						for _, i := range order {
							plantFile(t, boxes[i].Home()+"/go", "x")
							awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "it ends at once")
						}
						if at == files[1] && c.over {
							// TWO FILES, each as the person left it: nobody can tell that a change made in one belongs in the other.
							h.isAfter(t, settingsCases["nothing"], h.own, "", at)
							at = files[0]
						}
						h.isAfter(t, c, h.own, "", at)
						for _, file := range append(files[:], target) {
							if text, err := os.ReadFile(file); err == nil && strings.Contains(string(text), settingsServer) {
								t.Errorf("%s still holds a run's server: %q", file, text)
							}
							if left, err := filepath.Glob(file + "?*"); err != nil || len(left) != 0 {
								t.Errorf("beside the file are left %q (%v)", left, err)
							}
						}
					})
				}
			}
		}
	}
}

// A VALUE CHANGED BETWEEN TWO LAUNCHES AND CHANGED BACK WHILE BOTH WORK IS BACK once they are over, whichever ends
// first: changed back in the file the two homes' links lead to, or in one saved over the second's.
//
// Mutation, red: hold the file to the first launch, which wrote that value too.
func TestAValueChangedBackPastASecondLaunchStaysSo(t *testing.T) {
	t.Parallel()
	for name, h := range settingsHarnesses {
		for _, over := range []bool{false, true} {
			for _, order := range [][]int{{0, 1}, {1, 0}} {
				if name != "kimi-code" && name != "codex" && order[0] != 0 {
					continue
				}
				t.Run(fmt.Sprintf("%s/over the link %t/ending %v", name, over, order), func(t *testing.T) {
					t.Parallel()
					target := filepath.Join(t.TempDir(), "dotfiles", "settings")
					plantFile(t, target, h.own)
					var runners [2]*executor.Runner
					var boxes [2]sandbox.Sandbox
					var handles [2]sandbox.RunHandle
					var files [2]string
					for i := range boxes {
						runners[i], boxes[i] = h.box(t)
						files[i] = h.file(executor.PathsFor(boxes[i]))
						if err := errors.Join(os.MkdirAll(filepath.Dir(files[i]), 0o700), os.Symlink(target, files[i])); err != nil {
							t.Fatal(err)
						}
						if i == 1 {
							h.apply(t, settingsCases["a value changed"], target, "")
						}
						var err error
						if handles[i], err = runners[i].Start(t.Context(), boxes[i], settingsRequest(settingsServer+strconv.Itoa(i))); err != nil {
							t.Fatalf("run %d's launch: %v", i+1, err)
						}
						boxFileAppears(t, boxes[i], boxes[i].Home()+"/pid", "the stand-in to be at work")
					}
					at := map[bool]string{false: target, true: files[1]}[over]
					h.apply(t, settingsCase{over: over, edit: func(_ settingsHarness, m map[string]any, _ string) { m["model"] = "own-value" }}, at, "")
					for _, i := range order {
						plantFile(t, boxes[i].Home()+"/go", "x")
						awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "it ends at once")
					}
					h.isAfter(t, both(nil, func(settingsHarness, map[string]any, string) {}), h.own, "", target)
				})
			}
		}
	}
}
