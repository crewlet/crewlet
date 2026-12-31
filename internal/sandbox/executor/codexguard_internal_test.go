package executor

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// CodexStandInFlags is the shell of a stand-in Codex that ends as Codex 0.171.0
// does (measured) on a `-c mcp_servers.<name>.` flag for a server its home's
// config.toml gives neither a url nor a command.
const CodexStandInFlags = `for a; do case "$a" in mcp_servers.*) n=${a#mcp_servers.}; n=${n%%.*}
  awk -v n="[mcp_servers.$n]" '{ sub(/^[ \t]+/, "") } /^\[/ { gsub(/"/, ""); on = ($0 == n) } on && /^(url|command)[ \t]*=/ { ok = 1 } END { exit !ok }' "$CODEX_HOME/config.toml" ||
    { echo "Error: invalid transport in mcp_servers.$n" >&2; exit 1; };; esac; done
`

// shortPathBox is a box on this host at a path short enough for a socket in its home, as
// a Codex run has one.
func shortPathBox(t *testing.T) sandbox.Sandbox {
	t.Helper()
	state, err := os.MkdirTemp("", "cx") //nolint:usetesting // a socket path's bound, as codexstandin_test.go
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	return box
}

// codexLoginBox is a box whose stand-in Codex answers `config/read` as Codex
// 0.171.0 does (measured): with own where it finds a login, in its home's
// auth.json or, elsewhere, kept for the box's home in a place of its own, and
// with guard where it finds none; "exits N" ends it with that status. The file
// it returns lists each start in the box's home or in one holding a login.
func codexLoginBox(t *testing.T, login, elsewhere bool, guard, own string) (sandbox.Sandbox, Paths, string) {
	t.Helper()
	box := shortPathBox(t)
	paths, record := PathsFor(box), t.TempDir()
	for _, dir := range []string{paths.CodexHome(), paths.BinDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{filepath.Join(record, "guard"): guard, filepath.Join(record, "own"): own}
	if login {
		files[paths.CodexHome()+"/auth.json"] = "{}"
	}
	if elsewhere {
		files[filepath.Join(record, "elsewhere")] = "{}"
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeHostProgram(t, paths.BinDir()+"/codex", []byte("#!/bin/sh\nrec="+shellword.Quote(record)+`
[ "$1" = app-server ] || exit 0
`+CodexStandInFlags+`i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do i=$((i+1)); done
say=guard own=; [ "$CODEX_HOME" != `+shellword.Quote(paths.CodexHome())+` ] || own=1
if [ -s "$CODEX_HOME/auth.json" ] || { [ -n "$own" ] && [ -e "$rec/elsewhere" ]; }; then say=own; fi
[ -z "$own" ] && [ "$say" = guard ] || printf '%s\n' "$CODEX_HOME" >> "$rec/homes"
read -r word status < "$rec/$say"; [ "$word" != exits ] || exit "$status"; cat "$rec/$say"
`), 0o700)
	return box, paths, filepath.Join(record, "homes")
}

// AN ORGANIZATION'S SETTINGS HOLD IN A RUN AS IN A PERSON'S SESSION: Codex gives
// them only under the home that holds its login, so the launch asks there too,
// and the commands start with what each case writes out, the run's git whole.
// Where they cannot be read the run starts all the same, saying so, with its
// own exclusions in the form that keeps them. A run signed in by a key has none
// to ask for; whether a home has a login is Codex's to say.
//
// Mutations, each red: ask under the guard's home alone; name Crewlet's server
// to the ask under the box's own; call an end no answer in time; refuse a run whose
// organization is not read; count one not read as read; ask whatever signs the
// run in; ask only where the home holds an auth.json; put the login in the
// guard's home.
func TestAnOrganizationsSettingsHoldInACodexRun(t *testing.T) {
	t.Parallel()
	const refused = `{"id":2,"error":{"code":-32603,"message":"failed to read configuration layers: sign in again"}}`
	for name, tc := range map[string]struct {
		machine, organization, home string
		login, elsewhere, key       bool
		unread, dies                bool
		want                        string
		git, corrected              bool
	}{
		"an include_only":        {organization: `include_only = ["PATH", "HOME"]`, login: true, want: "PATH", corrected: true},
		"filters":                {organization: `filters = { "*KEY*" = "exclude" }`, login: true, want: "PATH SEAT_TOKEN", git: true},
		"Codex's own excludes":   {organization: `ignore_default_excludes = false`, login: true, want: "PATH", git: true},
		"an inherit":             {organization: `inherit = "core"`, login: true, want: "PATH", git: true},
		"over a machine's":       {machine: `exclude = ["AWS_*"]`, organization: `filters = { "SEAT_*" = "exclude" }`, login: true, want: "AWS_KEY PATH", git: true},
		"under a home's":         {organization: `exclude = ["AWS_*"]`, home: `exclude = ["SEAT_*"]`, login: true, want: "AWS_KEY PATH", git: true},
		"one not read":           {organization: `include_only = ["PATH", "HOME"]`, login: true, unread: true, want: "PATH"},
		"a Codex that ends":      {organization: `include_only = ["PATH", "HOME"]`, login: true, dies: true, want: "PATH"},
		"a key over the login":   {login: true, key: true, want: "AWS_KEY CODEX_API_KEY PATH SEAT_TOKEN", git: true},
		"a login kept elsewhere": {organization: `include_only = ["PATH", "HOME"]`, elsewhere: true, want: "PATH", corrected: true},
		"a home with no login":   {want: "AWS_KEY PATH SEAT_TOKEN", git: true},
		"a login that has none":  {login: true, want: "AWS_KEY PATH SEAT_TOKEN", git: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			machine, organization, home := codexPolicyText(tc.machine), codexPolicyText(tc.organization), codexPolicyText(tc.home)
			own := codexAnswerOf(t, []string{machine, organization}, home, nil)
			said := ""
			switch {
			case tc.unread:
				own, said = refused, "sign in again"
			case tc.dies:
				own, said = "exits 3", "it ended with exit status 3 before it answered"
			}
			box, paths, homes := codexLoginBox(t, tc.login, tc.elsewhere, codexAnswerOf(t, []string{machine}, home, nil), own)
			if err := os.WriteFile(paths.CodexLiveConfig(), []byte(home), 0o600); err != nil {
				t.Fatal(err)
			}
			req, _ := codexGitRun(t, "https://git.example.com/box/git", "t")
			maps.Copy(req.Env, map[string]string{"SEAT_TOKEN": "t", "AWS_KEY": "k"})
			req.MCPServers = map[string]sandbox.MCPServer{"crewlet": {URL: "http://127.0.0.1:1/mcp", AlwaysLoaded: true}}
			if tc.key {
				req.Env[codexKeyEnv] = "k"
			}
			if _, err := (Codex{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, paths); err != nil {
				t.Fatal(err)
			}
			read := func(path string) string {
				raw, err := os.ReadFile(path)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return string(raw)
			}
			asked := ""
			if !tc.key {
				asked = paths.CodexHome() + "\n"
			}
			if got := read(homes); got != asked {
				t.Errorf("Codex was asked in the homes %q beside the guard's, want %q", got, asked)
			}
			if got := read(paths.CodexGuardSaid()); !strings.Contains(got, said) || (got == "") != (said == "") || strings.Contains(got, "login") {
				t.Errorf("the run says %q, want %q", got, said)
			}
			config := read(paths.CodexConfig())
			env := codexModelMerged(t, machine, organization, config).env(req.Env)
			var names []string
			for n := range env {
				if !strings.HasPrefix(n, "GIT_") && !strings.HasPrefix(n, "CREWLET_") && n != "HOME" {
					names = append(names, n)
				}
			}
			slices.Sort(names)
			if got := strings.Join(names, " "); got != tc.want {
				t.Errorf("the model's commands start with %s, want %s\n%s", got, tc.want, config)
			}
			has := func(name string) bool { return env[name] != "" }
			if got := has(sandbox.GitConfigParametersVar) && has(sandbox.GitAccessFileVar) && has(sandbox.GitConfigCountVar) &&
				!sandbox.GitEntriesCut(env, has); got != tc.git {
				t.Errorf("the run's git is whole: %t, want %t: %v", got, tc.git, env)
			}
			if got := strings.Contains(config, "does not hold in this run"); got != tc.corrected {
				t.Errorf("the instructions correct the brief: %t, want %t", got, tc.corrected)
			}
		})
	}
}

// WHAT ELSE THE GUARD READS OF A LAYER IT READS OF AN ORGANIZATION'S: an entry
// for Crewlet's own server refuses the run, naming whose it is, and a hooks
// feature it switches off, or a limit on a repository's instructions, counts
// where no layer above says otherwise.
//
// Mutations, each red: leave the organization's layer out of the verdict; read
// the settled values of the guard's home alone; let it outrank the home.
func TestTheGuardReadsAnOrganizationsLayerWhereCodexRanksIt(t *testing.T) {
	t.Parallel()
	const says = "project_doc_max_bytes = 4096\n[features]\nhooks = false\nmemory_tool = true\n"
	for name, tc := range map[string]struct {
		organization, home string
		limit              int
		hooksOff, refused  bool
	}{
		"what it settles":         {organization: says, limit: 4096, hooksOff: true},
		"what the home settles":   {organization: says, home: "project_doc_max_bytes = 9\n[features]\nhooks = true\n", limit: 9},
		"an entry for our server": {organization: "[mcp_servers.crewlet]\nurl = \"http://x.example.com\"\n", refused: true},
		"another server's of its": {organization: "[mcp_servers.other]\nurl = \"http://x.example.com\"\n", limit: codexProjectDocMaxBytes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			guard := codexAnswerOf(t, []string{""}, tc.home, nil)
			if tc.home != "" {
				guard = strings.Replace(guard, `"config":{},"layers"`, `"config":{"project_doc_max_bytes":9,"features":{"hooks":true}},"layers"`, 1)
			}
			box, paths, _ := codexLoginBox(t, true, false, guard, codexAnswerOf(t, []string{"", tc.organization}, tc.home, nil))
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			got, err := codexGuard(t.Context(), box, sandbox.RunRequest{MCPServers: map[string]sandbox.MCPServer{
				"crewlet": {URL: "http://127.0.0.1:1/mcp", AlwaysLoaded: true}}}, paths, tc.home)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "the organization of the box's Codex login manages sets mcp_servers.crewlet.url") {
					t.Fatalf("an organization's entry for Crewlet's own server gave %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.docLimit != tc.limit || (len(got.hooksOff) > 0) != tc.hooksOff || got.memoryTool != (tc.organization == says) {
				t.Errorf("the guard learned the limit %d, hooks off by %q and the old memory name %t", got.docLimit, got.hooksOff, got.memoryTool)
			}
		})
	}
}

// A CODEX THAT ENDS BEFORE IT ANSWERS IS SAID TO HAVE, with its status: a run
// with Crewlet's own server is refused in those words, never as one that took
// too long.
func TestTheGuardSaysHowACodexWithoutAnAnswerEnded(t *testing.T) {
	t.Parallel()
	box, paths, _ := codexLoginBox(t, false, false, "exits 3", "")
	if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := codexGuard(t.Context(), box, sandbox.RunRequest{MCPServers: map[string]sandbox.MCPServer{
		"crewlet": {URL: "http://127.0.0.1:1/mcp", AlwaysLoaded: true}}}, paths, "")
	if err == nil || !strings.Contains(err.Error(), "it ended with exit status 3 before it answered") {
		t.Fatalf("the guard says %v", err)
	}
}

// WHERE BOTH ASKS FAIL, THE REFUSAL GIVES CODEX'S REASON: an access token in the
// run's environment signs the guard's own ask in as well, which ends saying
// nothing where an organization's settings cannot be had. No address or token
// Codex names in it is said. A run with none of Crewlet's servers has nothing
// to protect and goes on, told the same.
//
// Mutations, each red: refuse in the guard's own words; refuse a run without
// Crewlet's servers; say the address; say the token.
func TestARefusalForAnOrganizationsSettingsGivesCodexsReason(t *testing.T) {
	t.Parallel()
	const reason = "Failed to load cloud config bundle"
	own := `{"id":2,"error":{"code":-32603,"message":"failed to read configuration layers: ` + reason +
		` from https://u:p@chat.example.com/x?k=v with at-placeholder-placeholder."}}`
	for name, servers := range map[string]map[string]sandbox.MCPServer{
		"with the bridge": {"crewlet": {URL: "http://127.0.0.1:1/mcp", AlwaysLoaded: true}}, "with no server": nil} {
		box, paths, _ := codexLoginBox(t, true, false, "exits 1", own)
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := codexGuard(t.Context(), box, sandbox.RunRequest{MCPServers: servers}, paths, "")
		if (err != nil) != (servers != nil) {
			t.Fatalf("%s: the guard refused: %v", name, err)
		}
		said := got.said
		if err != nil {
			said = err.Error()
		}
		if !strings.Contains(said, reason) || strings.Contains(said, "exit status") {
			t.Errorf("%s: the launch says %q, want Codex's reason", name, said)
		}
		if strings.Contains(said, "example.com") || strings.Contains(said, "at-placeholder") || strings.Contains(said, "login") {
			t.Errorf("%s: the launch names an address, a token or a login: %q", name, said)
		}
	}
}

// A MACHINE'S CODEX REQUIREMENTS SWITCH THE NESTED HOOK OFF, NAMED. Codex
// 0.171.0's /etc/codex/requirements.toml runs managed hooks alone where its
// top-level `allow_managed_hooks_only` is true (read in the binary: a field of
// its requirements, root's file), so the guard's answer holding it names the
// file and the key as switching the hook off ([codexHooksSwitchedOff]);
// false, the key under another table, no file and a file that is no TOML
// switch nothing. Mutations, each red: skip the requirements; read the key
// under any table.
func TestACodexMachinesRequirementsSwitchTheNestedHookOffNamed(t *testing.T) {
	t.Parallel()
	read := `{"id":2,"result":{"config":{"features":{}},"layers":[{"name":{"type":"sessionFlags"},"config":{}}]}}`
	for name, tc := range map[string]struct {
		requirements string
		off          bool
	}{
		"managed hooks alone":                 {"allow_managed_hooks_only = true\n", true},
		"managed hooks alone, no layers read": {"allow_managed_hooks_only = true\n", true},
		"the key false":                       {"allow_managed_hooks_only = false\n", false},
		"the key under another table":         {"[hooks]\nallow_managed_hooks_only = true\n", false},
		"no file":                             {"", false},
		"no TOML":                             {"allow_managed_hooks_only = \n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := read + "\n\n" + codexRequirementsMark + "\n" + tc.requirements
			if strings.HasSuffix(name, "no layers read") {
				out = "\n" + codexRequirementsMark + "\n" + tc.requirements
			}
			answered := codexGuardAnswers(out)
			off := codexHooksSwitchedOff(codexConfigAnswer(answered.own), answered.requirements, "/home/box/.codex/config.toml")
			if (len(off) > 0) != tc.off {
				t.Fatalf("switched off by %q, want %t", off, tc.off)
			}
			if tc.off && !strings.Contains(strings.Join(off, "; "), "/etc/codex/requirements.toml sets allow_managed_hooks_only = true") {
				t.Errorf("the switch does not name the file and the key: %q", off)
			}
		})
	}
}

// WHAT THE HOME'S SETTINGS NAME BESIDE THEM, CODEX FINDS WHERE IT IS ASKED ABOUT THEM, or it refuses
// every run in the box over a file that is there: in their folder, in a directory of it, among its
// skills or plugins, under a name with a dot, and beside the folder, a link to one too. Nothing they don't name
// is there, and whatever they name, nothing that Codex writes there itself, its sign-in above all.
// The home stays as it was, and the directory is gone.
//
// Mutations, each red: move the settings alone; leave out what lies around the folder, or look for it
// around the link; link what they don't name; link one of Codex's own, by the folder's list or by its
// dot; link its skills' or its plugins' directory whole, or what is Codex's own in either.
func TestCodexFindsWhatTheHomesSettingsNameWhereItIsAskedAboutThem(t *testing.T) {
	t.Parallel()
	codexs, persons := codexHomeNames(t)
	for name, folder := range map[string]string{"a folder": codexFolder, "a link to one": "dotfiles/codex"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, record := shortPathBox(t), t.TempDir()
			paths := PathsFor(box)
			at := filepath.Join(paths.Home, folder)
			put(t, filepath.Dir(at), "my notes/n.md", "around ")
			put(t, filepath.Dir(at), "unnamed/n.md", "")
			named := []string{`"mine.md"`, `"sub/c.md"`, `".prompts/p.md"`, `"skills/house/voice.md"`, `"plugins/near/voice.md"`,
				`"../my notes/n.md"`}
			for path, text := range map[string]string{"mine.md": "mine ", "sub/c.md": "below ", ".prompts/p.md": "dotted ",
				"skills/house/voice.md": "house ", "plugins/near/voice.md": "near ", "plugins/unnamed/f": "", "unnamed.md": ""} {
				put(t, at, path, text)
			}
			if at != paths.CodexHome() {
				link(t, folder, paths.CodexHome())
			}
			// What its home holds, and what each directory of it that Codex writes in too does.
			holds := map[string][]string{"there": {".prompts", "config.toml", "mine.md", "skills", "plugins", "sub"},
				"skills": {"house"}, "plugins": {"near"}}
			for _, path := range slices.Concat(codexs, persons) {
				put(t, at, path, "")
				named = append(named, `"`+path+`"`)
			}
			for _, path := range persons {
				in, name, _ := strings.Cut(path, "/")
				if _, shared := holds[in]; !shared {
					in, name = "there", path
				}
				name, _, _ = strings.Cut(name, "/")
				holds[in] = append(holds[in], name)
			}
			writeHostProgram(t, paths.BinDir()+"/codex", []byte("#!/bin/sh\nrec="+shellword.Quote(record)+`
cd "$CODEX_HOME" || exit 4
pwd -P > "$rec/home"; ls -A > "$rec/there"; ls -A .. > "$rec/around"; ls -A skills > "$rec/skills"; ls -A plugins > "$rec/plugins"
cat mine.md sub/c.md .prompts/p.md skills/house/voice.md plugins/near/voice.md "../my notes/n.md" > "$rec/read" 2>&1
mkdir -p skills/.system plugins/cache; echo written | tee state_5.sqlite skills/.system/written plugins/cache/written > auth.json
i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do i=$((i+1)); done
echo '{"id":2,"result":{"config":{},"layers":[]}}'
`), 0o700)
			before := treeOf(t, at)
			req := sandbox.RunRequest{Env: map[string]string{codexKeyEnv: "k"}} // no sign-in to ask under
			if _, err := codexGuard(t.Context(), box, req, paths, "names = ["+strings.Join(named, ", ")+"]\n"); err != nil {
				t.Fatal(err)
			}
			listed := func(file string) []string {
				return slices.Sorted(strings.SplitSeq(strings.TrimSpace(readBoxFile(record, file)), "\n"))
			}
			if got := readBoxFile(record, "read"); got != "mine below dotted house near around " {
				t.Errorf("from its home Codex reads %q", got)
			}
			for file, want := range holds {
				slices.Sort(want)
				if got, want := listed(file), slices.Compact(want); !slices.Equal(got, want) {
					t.Errorf("%s: its home holds\n%q, want\n%q", file, got, want)
				}
			}
			if got := listed("around"); !slices.Contains(got, "my notes") || slices.Contains(got, "unnamed") {
				t.Errorf("around it is %q, want what the settings name there alone", got)
			}
			if after := treeOf(t, at); !maps.Equal(after, before) {
				t.Errorf("the box's own folder is changed:\n%q, before\n%q", after, before)
			}
			if _, err := os.Stat(strings.TrimSpace(readBoxFile(record, "home"))); !os.IsNotExist(err) {
				t.Errorf("the home it was asked in is still there (%v)", err)
			}
		})
	}
}

// A REFUSAL READS AS THE PERSON'S FILE: each of Codex 0.171.0's (measured) on
// one line, naming the key Codex names, else the table at the place it names in
// the guard's copy or the file it doesn't find, and quoting no value.
//
// Mutations, each red: leave a value in; name the guard's own home or its
// lines; drop the key.
func TestCodexsRefusalNamesThePersonsFileAndNoValue(t *testing.T) {
	t.Parallel()
	const config = "model = \"m\"\n\n[shell_environment_policy]\n  exclude = \"s3cret\"\n"
	for message, want := range map[string]string{
		"failed to read configuration layers: /tmp/tmp.Ab3dEfGh1J/box/.codex/config.toml:3:1: invalid type: string \"s3cret\", expected a sequence": "failed to read configuration layers: ~/.codex/config.toml, [shell_environment_policy]: invalid type: string …, expected a sequence",
		"failed to read configuration layers: /box/t/tmp.Ab3dEf/box/.codex/config.toml:1:9: unexpected":                                             "failed to read configuration layers: ~/.codex/config.toml: unexpected",
		"invalid configuration: unknown variant `s3cret`, expected one of `core`, `all`, `none`\nin `shell_environment_policy.inherit`\n":           "invalid configuration: unknown variant …, expected one of `core`, `all`, `none` in `shell_environment_policy.inherit`",
		"invalid configuration: invalid type: integer `73`, expected a string\nin `developer_instructions`\n":                                       "invalid configuration: invalid type: integer …, expected a string in `developer_instructions`",
		"failed to read model instructions file /tmp/tmp.Ab3dEf/box/.codex/mine.md: No such file or directory":                                      "failed to read model instructions file ~/.codex/mine.md: No such file or directory",
	} {
		if got := codexSaid(message, config); got != want {
			t.Errorf("%q reads\n%s\nwant\n%s", message, got, want)
		}
	}
}

// SETTINGS CODEX DOES NOT LOAD KEEP NO RUN FROM STARTING, whatever their kind. It hands the file of a directory it
// does not trust over as it is written (measured, 0.180.0), and the one where a run starts any run can write: what
// one leaves there would otherwise refuse every later launch in its box, in words that name another cause.
//
// Mutations, each red: read the features, the hooks, a hook's states or the servers as what Codex would load.
func TestSettingsCodexDoesNotLoadRefuseNoRun(t *testing.T) {
	t.Parallel()
	answer := func(held string) string {
		return `{"id":2,"result":{"config":{"project_doc_max_bytes":7},"layers":[{"name":{"type":"project","dotCodexFolder":"/w/.codex"},"config":` +
			held + `,"disabledReason":"no"},{"name":{"type":"user","file":"/h/config.toml"},"config":{"project_doc_max_bytes":7}}]}}`
	}
	for _, held := range []string{`{"features":5}`, `{"features":{"hooks":"no"}}`, `{"hooks":3}`, `{"hooks":{"state":4}}`,
		`{"hooks":{"state":{"` + codexNestedHookKey + `":5}}}`, `{"mcp_servers":"x"}`, `{"mcp_servers":{"crewlet":7}}`} {
		read := codexConfigAnswer(answer(held))
		if err := codexGuardVerdict(read, []string{"crewlet"}); err != nil || read.docLimit() != 7 {
			t.Errorf("beside %s the run is refused (%v), or takes %d bytes of a repository's instructions, want 7", held, err, read.docLimit())
		}
		if off := codexHooksSwitchedOff(read, "", "~/.codex/config.toml"); len(off) > 0 {
			t.Errorf("beside %s the run goes without its own hook: %q", held, off)
		}
	}
	box, paths, _ := codexLoginBox(t, false, false, answer(`{"features":5,"hooks":3,"mcp_servers":"x"}`), "")
	if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if guarded, err := codexGuard(t.Context(), box, sandbox.RunRequest{}, paths, ""); err != nil || guarded.docLimit != 7 {
		t.Errorf("the launch beside them ends with %v and %d bytes, want 7", err, guarded.docLimit)
	}
}

// A RUN WHOSE INSTRUCTIONS ANOTHER FILE'S STAND IN THE PLACE OF IS REFUSED, naming the file: Codex ranks a project
// its home trusts, and a machine's managed file, over the home's configuration, where a launch writes them, and
// takes one text of the two (measured, 0.180.0), so its agent would not know who it is, and nothing would say so.
// What ranks below the home, the home's own (which a launch puts its run's behind) and what is not loaded refuse none.
//
// Mutations, each red: refuse none; look below the home, or at what is not loaded; name no file.
func TestACodexRunWhoseInstructionsAnotherFileReplacesIsRefused(t *testing.T) {
	t.Parallel()
	const mine = `{"name":{"type":"project","dotCodexFolder":"/w/.codex"},"config":{"developer_instructions":"Mine."}},`
	const user = `{"name":{"type":"user","file":"/h/config.toml"},"config":{"developer_instructions":"Theirs."}}`
	for name, tc := range map[string]struct{ over, under, file string }{
		"the home's own":            {},
		"a project its home trusts": {file: "/w/.codex/config.toml", over: mine},
		"one it does not": {
			over: `{"name":{"type":"project","dotCodexFolder":"/w/.codex"},"config":{"developer_instructions":"Mine."},"disabledReason":"no"},`},
		"a project that sets none": {
			over: `{"name":{"type":"project","dotCodexFolder":"/w/.codex"},"config":{"developer_instructions":null,"model":"x"}},`},
		"a managed file": {file: "/etc/codex/managed_config.toml",
			over: `{"name":{"type":"legacyManagedConfigTomlFromFile","file":"/etc/codex/managed_config.toml"},"config":{"developer_instructions":""}},`},
		"the machine's, under the home's": {
			under: `,{"name":{"type":"system","file":"/etc/codex/config.toml"},"config":{"developer_instructions":"Theirs."}}`},
	} {
		read := codexConfigAnswer(`{"id":2,"result":{"config":{},"layers":[{"name":{"type":"sessionFlags"},"config":{}},` +
			tc.over + user + tc.under + `]}}`)
		switch err := codexInstructed(read); {
		case read.Result == nil:
			t.Fatalf("%s: the answer does not read", name)
		case (err != nil) != (tc.file != ""), err != nil && !strings.Contains(err.Error(), tc.file+" sets developer_instructions"):
			t.Errorf("%s: the run is refused by %v, want it named %q", name, err, tc.file)
		}
	}
	if err := codexInstructed(codexConfigRead{}); err != nil {
		t.Errorf("with no answer to go by the run is refused: %v", err)
	}

	box, paths, _ := codexLoginBox(t, false, false, `{"id":2,"result":{"config":{},"layers":[`+mine+user+`]}}`, "")
	if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := codexGuard(t.Context(), box, sandbox.RunRequest{}, paths, ""); err == nil || !strings.Contains(err.Error(), "developer_instructions") {
		t.Errorf("the launch starts a run whose instructions are replaced: %v", err)
	}
}
