package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// homeRefused is the launch's refusal of r's home, nil where it took it.
func homeRefused(t *testing.T, err error) *homeRefusal {
	t.Helper()
	var refused *homeRefusal
	if err != nil && !errors.As(err, &refused) {
		t.Fatalf("the launch failed other than on its home: %v", err)
	}
	return refused
}

// A HOME DECLARING THE RUN'S HOOK OR SERVER REFUSES THE START, naming the
// file, before any checkout is judged: each hooks.json and mcp_config.json
// agy loads from the home (the customization root's, the root spellings' and
// the antigravity-cli home's, which a first start moves to the customization
// root, and their plugins', and the builtin plugins'), where its hook is a
// top-level key or its server one of `mcpServers`. A file agy does not load, a
// checkout's, Crewlet's own server name and the name elsewhere pass.
//
// Mutations, each red: drop a spelling, the customization root or the
// plugin-only directory; take a plugin-only or an agents-only directory's
// root files; hold the home to Crewlet's own name; judge the checkouts first.
func TestAHomeDeclaringTheRunsHookOrServerRefusesTheStart(t *testing.T) {
	t.Parallel()
	const both = `{"crewlet_cd34":{"enabled":false},"mcpServers":{"crewlet_ab12":{}}}`
	const hook, server = "declares a hook named crewlet_cd34", "declares an MCP server named crewlet_ab12"
	type homeCase struct{ file, body, refused string }
	cases := map[string]homeCase{
		"no file":             {},
		"not loaded":          {".gemini/plugins/p/hooks.json", both, ""},
		"too deep":            {".agents/plugins/m/p/hooks.json", both, ""},
		"cli home hooks":      {".gemini/antigravity-cli/hooks.json", both, hook},
		"cli home servers":    {".gemini/antigravity-cli/mcp_config.json", both, server},
		"builtin root":        {".gemini/antigravity-cli/builtin/mcp_config.json", both, ""},
		"gemini root":         {".gemini/mcp_config.json", both, ""},
		"gemini plugin":       {".gemini/plugins/p/mcp_config.json", both, ""},
		"another gemini dir":  {".gemini/antigravity/mcp_config.json", both, ""},
		"a checkout's":        {"repo/.agents/hooks.json", both, ""},
		"a checkout's plugin": {"repo/.agent/plugins/p/hooks/hooks.json", both, ""},
		"crewlet's own":       {".gemini/config/mcp_config.json", `{"mcpServers":{"crewlet":{}}}`, ""},
		"in a command":        {".agents/mcp_config.json", `{"mcpServers":{"ci":{"command":"crewlet_ab12"}}}`, ""},
		"hook as server":      {".agents/mcp_config.json", `{"mcpServers":{},"crewlet_cd34":{}}`, ""},
		"another hook":        {".gemini/config/hooks.json", `{"ci":{"enabled":false}}`, ""},
		"config hooks":        {".gemini/config/hooks.json", both, hook},
		"config servers":      {".gemini/config/mcp_config.json", both, server},
	}
	for _, plugins := range []string{".gemini/config/plugins/p/", ".gemini/antigravity-cli/plugins/p/",
		".gemini/antigravity-cli/builtin/plugins/swarm/"} {
		for f, what := range map[string]string{"hooks.json": hook, "hooks/hooks.json": hook, "mcp_config.json": server} {
			cases[plugins+f] = homeCase{plugins + f, both, what}
		}
	}
	for _, dir := range repoconfig.Roots(repoconfig.AntigravityCLI) {
		for f, what := range map[string]string{"hooks.json": hook, "mcp_config.json": server,
			"plugins/p/hooks.json": hook, "plugins/p/hooks/hooks.json": hook, "plugins/p/mcp_config.json": server} {
			cases[dir+"/"+f] = homeCase{dir + "/" + f, both, what}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"repo/.git/": "", ".gemini/config/hooks.json": `{"someone_else":{}}`}
			if tc.file != "" {
				files[tc.file] = tc.body
			}
			r := newRepoRun(t, files)
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			switch {
			case (refused != nil) != (tc.refused != ""):
				t.Errorf("refused the start %v, want %v: %v", refused != nil, tc.refused != "", err)
			case refused == nil:
			case refused.file != filepath.Join(r.work, tc.file) || !strings.HasPrefix(refused.what, tc.refused):
				t.Errorf("the refusal names %q and %q, want %q and %q", refused.file, refused.what,
					filepath.Join(r.work, tc.file), tc.refused)
			default:
				if _, serr := os.Stat(r.state); !errors.Is(serr, fs.ErrNotExist) {
					t.Errorf("the launch went on to its checkouts past a refused home (%v)", serr)
				}
			}
		})
	}
}

// A HOME DEFINING THE RUN'S AGENT REFUSES THE START, naming the file: in the
// agents directory of the customization root, a root spelling, ~/.gemini or
// the antigravity-cli home, or of a plugin of any of them, by the file's name
// or its frontmatter's `name:`, quoted or not. Another or a longer name, a
// checkout's definition, one nested deeper and the builtin's pass.
//
// Mutations, each red: drop a spelling, the plugins' agents or the
// agents-only directories; match the file's name alone.
func TestAHomeDefiningTheRunsAgentRefusesTheStart(t *testing.T) {
	t.Parallel()
	named := func(name string) string { return "---\nname: " + name + "\ntools: []\n---\nbody\n" }
	type agentCase struct {
		file, body string
		refused    bool
	}
	cases := map[string]agentCase{
		"config by name":  {".gemini/config/agents/mine.md", named(runAgent), true},
		"config by file":  {".gemini/config/agents/" + runAgent + ".md", "no frontmatter\n", true},
		"quoted name":     {"_agent/agents/mine.md", named(`"` + runAgent + `"`), true},
		"another name":    {".agents/agents/" + "crewlet-000000.md", named("crewlet-000000"), false},
		"a longer name":   {".agents/agents/mine.md", named(runAgent + "0"), false},
		"a checkout's":    {"repo/.agents/agents/" + runAgent + ".md", named(runAgent), false},
		"cli home agents": {".gemini/antigravity-cli/agents/" + runAgent + ".md", named(runAgent), true},
		"gemini agents":   {".gemini/agents/mine.md", named(runAgent), true},
		"nested":          {".gemini/config/agents/sub/" + runAgent + ".md", named(runAgent), false},
		"builtin agents":  {".gemini/antigravity-cli/builtin/agents/" + runAgent + ".md", named(runAgent), false},
		"another dir":     {".gemini/antigravity/agents/" + runAgent + ".md", named(runAgent), false},
	}
	for _, dir := range []string{".gemini/config", ".gemini/antigravity-cli", ".gemini"} {
		cases[dir+" plugin"] = agentCase{dir + "/plugins/p/agents/mine.md", named(runAgent), true}
	}
	for _, dir := range repoconfig.Roots(repoconfig.AntigravityCLI) {
		cases[dir+" by file"] = agentCase{dir + "/agents/" + runAgent + ".md", "no frontmatter\n", true}
		cases[dir+" by name"] = agentCase{dir + "/agents/mine.md", named(runAgent), true}
		cases[dir+" plugin"] = agentCase{dir + "/plugins/p/agents/" + runAgent + ".md", "x", true}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepoRun(t, map[string]string{"repo/.git/": "", tc.file: tc.body})
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			const what = "defines an agent named " + runAgent + ", the name of this run's own agent"
			switch {
			case (refused != nil) != tc.refused:
				t.Errorf("refused the start %v, want %v: %v", refused != nil, tc.refused, err)
			case refused != nil && (refused.file != filepath.Join(r.work, tc.file) || refused.what != what):
				t.Errorf("the refusal names %q and %q, want %q and %q", refused.file, refused.what,
					filepath.Join(r.work, tc.file), what)
			}
		})
	}
}

// A HOME FILE SWAPPED FOR A FIFO IS NEVER WAITED ON, AND ONE THAT CANNOT BE
// READ REFUSES THE START: where a process in a reused box puts a FIFO at a
// hooks.json the launch found, between its listing and its open, or a
// directory or a FIFO at an agents file between its stat and its read, the
// open answers at once and the start is refused, the launch unable to tell
// whether the file names the run's own. A hang is bounded by the test
// binary's -timeout. Not parallel: it stands in for checkoutFiles.
//
// Mutations, each red: read a home file past checkoutFiles (os.ReadFile:
// nothing is swapped); answer an unreadable file, or an agents FIFO, as
// naming nothing.
func TestAHomeFileSwappedOrUnreadableRefusesTheStartAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		file, body, says string
		dir              bool
	}{
		"fifo at hooks.json": {".gemini/config/hooks.json", `{"someone_else":{}}`,
			"holds no hooks the launch can read", false},
		"dir at an agents file": {".agents/agents/a.md", "---\nname: someone-else\n---\n",
			"cannot be read to tell whether it defines this run's own agent", true},
		"fifo at an agents file": {".gemini/config/agents/a.md", "---\nname: someone-else\n---\n",
			"cannot be read to tell whether it defines this run's own agent", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRun(t, map[string]string{tc.file: tc.body})
			swap := swapAt(t, filepath.Base(r.work), 1, tc.file)
			swap.dir = tc.dir
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			if !swap.swapped || refused == nil || refused.file != filepath.Join(r.work, tc.file) ||
				!strings.HasPrefix(refused.what, tc.says) {
				t.Errorf("swapped %v; the launch answered %v, want the home's %s refused: %s", swap.swapped, err,
					tc.file, tc.says)
			}
		})
	}
}

// A REFUSED HOME FAILS CHECKOUT-LAUNCH ON ONE LINE OF ITS OWN: it exits 1,
// its stderr naming the file quoted, so a plugin directory named with a
// newline forges no line, and what it declares.
//
// Mutations, each red: exit 0 on a refused home; write the file unquoted.
func TestARefusedHomeFailsTheLaunchOnALineOfItsOwn(t *testing.T) {
	t.Parallel()
	const plugin = "x\nnotehelper: y"
	r := newRepoRun(t, map[string]string{".gemini/config/plugins/" + plugin + "/hooks.json": `{"crewlet_cd34":{}}`})
	rc := gated()
	rc.Home = agyHome(r.work)
	raw, err := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, RepoConfig: rc,
		checkoutSpec: agyLaunchSpec()})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "launch.json")
	if err = os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := runCheckoutLaunch(t.Context(), flags{config: config}, strings.NewReader(""), &bytes.Buffer{}, &stderr,
		func(string) string { return "" })
	file := filepath.Join(r.work, ".gemini/config/plugins", plugin, "hooks.json")
	want := `notehelper: the home's "` + strings.ReplaceAll(file, "\n", `\n`) + `" declares a hook named ` +
		"crewlet_cd34, a name Crewlet keeps for its own, so the run does not start: change it there\n"
	if code != exitError || stderr.String() != want {
		t.Errorf("checkout-launch exited %d saying\n%q\nwant %d saying\n%q", code, stderr.String(), exitError, want)
	}
}

// A HOME FILE IS READ AS AGY PARSES IT (measured on 1.5.30): mcp_config.json
// as JSON with comments and trailing commas, a root's or plugin's hooks.json
// as plain JSON whatever the plugin is named, past a BOM, escapes decoded: a
// name there refuses the start, one in a comment, a string or a file holding
// no object does not. A file that does not parse refuses where it quotes a
// run's name (a form nobody measured may load), as does one past the bound.
//
// Mutations, each red: drop the BOM; read mcp_config.json as plain JSON, a
// hooks.json with comments or a plugin `hooks`'s as its hooks/hooks.json; cut
// a comment in a string; end one at a CR; match a name by bytes; pass an
// unparsable file quoting a run's name, or refuse one quoting none; refuse a
// file holding no object; read past no bound.
func TestAHomeFileIsReadAsAgyParsesIt(t *testing.T) {
	t.Parallel()
	const hook, server = "declares a hook named crewlet_cd34", "declares an MCP server named crewlet_ab12"
	const unread = "holds no MCP servers the launch can read"
	const noJSON, noJSONHook = "is no JSON the launch can parse and names crewlet_ab12",
		"is no JSON the launch can parse and names crewlet_cd34"
	const servers, hooks = ".gemini/config/mcp_config.json", ".agents/hooks.json"
	const own = `{"mcpServers":{"crewlet_ab12":{}}}`
	big := `{"mcpServers":{"ci":{}},"pad":"` + strings.Repeat("x", repoconfig.MaxBytes) + `","mcpServers":{"crewlet_ab12":{}}}`
	for name, tc := range map[string]struct{ file, body, refused string }{
		"servers":                {servers, own, server},
		"servers bom":            {servers, "\ufeff" + own, server},
		"servers line comment":   {servers, "// one\n" + own + " // two", server},
		"servers block comment":  {servers, `{/* "x": */"mcpServers":{/**/"crewlet_ab12":{}}}`, server},
		"servers commas":         {servers, `{"mcpServers":{"ci":{},"crewlet_ab12":{"args":[1,],}, // c` + "\n},}", server},
		"servers url":            {servers, `{"mcpServers":{"ci":{"url":"http://x/*"},"crewlet_ab12":{}}}`, server},
		"servers quote":          {servers, `{"mcpServers":{"ci":{"a":"\"//"},"crewlet_ab12":{}}}`, server},
		"servers in a comment":   {servers, `{"mcpServers":{} /* ,"mcpServers":{"crewlet_ab12":{}} */}`, ""},
		"servers in a string":    {servers, `{"mcpServers":{"ci":{"command":"{\"crewlet_ab12\":{}}"}}}`, ""},
		"servers escaped":        {servers, `{"mcpServers":{"crewlet\u005fab12":{}}}`, server},
		"servers escaped upper":  {servers, `{"mcpServers":{"crewlet\u005Fab12":{}}} x`, noJSON},
		"servers hash comment":   {servers, "# c\n" + own, noJSON},
		"servers unquoted":       {servers, `{mcpServers:{crewlet_ab12:{}}}`, ""},
		"servers single-quoted":  {servers, `{'mcpServers':{'crewlet_ab12':{}}}`, ""},
		"servers trailing text":  {servers, own + " x", noJSON},
		"servers open comment":   {servers, own + " /*", noJSON},
		"servers open, ci":       {servers, `{"mcpServers":{"ci":{}}} /*`, ""},
		"servers double comma":   {servers, `{"mcpServers":{"crewlet_ab12":{},,}}`, noJSON},
		"servers commas, ci":     {servers, `{"mcpServers":{"ci":{},,}}`, ""},
		"servers escaped, open":  {servers, `{"mcpServers":{"crewlet\u005fab12":{}}} /*`, noJSON},
		"a quote in a comment":   {servers, `// see "notes` + "\n" + `{"mcpServers":{"crewlet\u005fab12":{}}} /*`, noJSON},
		"one in a block comment": {servers, `/* a "b */` + "\n" + `{"mcpServers":{"crewlet\u005fab12":{},,}}`, noJSON},
		"one in single quotes":   {servers, `{"mcpServers":{"ci":{"x":'a"b'},"crewlet\u005fab12":{}}}`, noJSON},
		"every byte escaped":     {servers, `{"mcpServers":{"` + escaped("crewlet_ab12") + `":{}}} x`, noJSON},
		"servers in an array":    {servers, "[" + own + "]", ""},
		"servers null":           {servers, "null", ""},
		"servers string":         {servers, `"crewlet_ab12"`, ""},
		"servers empty":          {servers, "", ""},
		"servers blank":          {servers, "\ufeff \n\t", ""},
		"servers comment alone":  {servers, "// crewlet_ab12", ""},
		"a comment to a CR":      {servers, "// c\r" + own, ""},
		"a comment to a U+2028":  {servers, "// c\u2028" + own, ""},
		"a comment to a CRLF":    {servers, "// c\r\n" + own, server},
		"a key after a CR":       {servers, `{"mcpServers":{"ci":{}} // ` + "\r" + `,"mcpServers":{"crewlet_ab12":{}}` + "\n}", ""},
		"a key after a LF":       {servers, `{"mcpServers":{"ci":{}} // ` + "\n" + `,"mcpServers":{"crewlet_ab12":{}}` + "\n}", server},
		"a comment quoting it":   {servers, `// was "crewlet_ab12"` + "\n", ""},
		"comments quoting it":    {servers, "\ufeff/* \"crewlet_ab12\" */ // \"crewlet_ab12\"", ""},
		"hooks comment quoting":  {hooks, `// was "crewlet_cd34"`, ""},
		"an open comment":        {servers, `/* "crewlet_ab12"`, noJSON},
		"servers not an object":  {servers, `{"mcpServers":["crewlet_ab12"]}`, unread},
		"servers past the bound": {servers, big, unread},
		"hooks":                  {hooks, `{"crewlet_cd34":{}}`, hook},
		"hooks bom":              {hooks, "\ufeff" + `{"crewlet_cd34":{}}`, hook},
		"hooks escaped":          {hooks, `{"crewlet\u005fcd34":{}}`, hook},
		"hooks line comment":     {hooks, "// c\n" + `{"crewlet_cd34":{}}`, noJSONHook},
		"hooks comment, ci":      {hooks, "// c\n" + `{"ci":{}}`, ""},
		"hooks comma":            {hooks, `{"crewlet_cd34":{},}`, noJSONHook},
		"hooks double comma":     {hooks, `{"ci":{},,"crewlet_cd34":{}}`, noJSONHook},
		"hooks single-quoted":    {hooks, `{'crewlet_cd34':{}}`, ""},
		"hooks in an array":      {hooks, `[{"crewlet_cd34":{}}]`, ""},
		"hooks empty":            {hooks, "", ""},
		"nested hooks comment":   {".agents/plugins/p/hooks/hooks.json", "// c\n" + `{"crewlet_cd34":{},}`, hook},
		"plugin named hooks":     {".agents/plugins/hooks/hooks.json", "// c\n" + `{"crewlet_cd34":{}}`, noJSONHook},
		"its nested hooks":       {".agents/plugins/hooks/hooks/hooks.json", "// c\n" + `{"crewlet_cd34":{},}`, hook},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepoRun(t, map[string]string{tc.file: tc.body})
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			switch {
			case (refused != nil) != (tc.refused != ""):
				t.Errorf("refused the start %v, want %v: %v", refused != nil, tc.refused != "", err)
			case refused != nil && !strings.HasPrefix(refused.what, tc.refused):
				t.Errorf("the refusal says %q, want %q", refused.what, tc.refused)
			}
		})
	}
}

// escaped is name with every byte a `\uXXXX` escape, the longest a JSON
// string holding it runs.
func escaped(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		fmt.Fprintf(&b, `\u%04x`, c)
	}
	return b.String()
}

// A FILE THAT DOES NOT PARSE IS SEARCHED IN MEMORY ONE NAME LONG: the search
// for a run's name in a file of empty strings, of escapes, or of escaped
// quotes, each a string to try, costs the allocations an empty file does and
// a few KiB however long the file. 1 MiB shows that as well as the 64 MiB a
// launch reads would, at a sixty-fourth of the cost. Not parallel: the counts
// are the whole process's.
//
// Mutations, each red: keep every string read; decode each with
// encoding/json; take a buffer as long as the file.
func TestAnUnparsableFileIsSearchedInBoundedMemory(t *testing.T) {
	names := []string{"crewlet", "crewlet_ab12"}
	empty := testing.AllocsPerRun(1, func() { quotesName(nil, names) })
	const size = 1 << 20
	for name, unit := range map[string]string{"empty strings": `"",`, "escapes": `"\u0041\n",`,
		"escaped quotes": `\"`} {
		raw := append(bytes.Repeat([]byte(unit), size/len(unit)), " x"...)
		if got := testing.AllocsPerRun(1, func() { quotesName(raw, names) }); got > empty+1 {
			t.Errorf("%s: the search made %v allocations over %d bytes, want at most %v", name, got, len(raw), empty+1)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		quotesName(raw, names)
		runtime.ReadMemStats(&after)
		if got := after.TotalAlloc - before.TotalAlloc; got > 16<<10 {
			t.Errorf("%s: the search allocated %d bytes over %d, want at most 16 KiB", name, got, len(raw))
		}
	}
}

// THE HOME AGY 1.5.30 WRITES FOR ITSELF STARTS THE RUN: a fresh home's first
// start leaves an empty ~/.gemini/config/mcp_config.json and the rest of
// testdata/agy/1.5.30/fresh-home (measured), which every later start of the
// box finds; it declares nothing, so it refuses none.
//
// Mutation, red: refuse a file that holds no object.
func TestTheHomeAgyWritesForItselfStartsTheRun(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, nil)
	if err := os.CopyFS(r.work, os.DirFS(filepath.Join("testdata", "agy", "1.5.30", "fresh-home"))); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(r.work, ".gemini/config/mcp_config.json")); err != nil || info.Size() != 0 {
		t.Fatalf("the fixture holds no empty mcp_config.json as agy writes it (%v)", err)
	}
	if _, err := r.launchHome(t, gated(), nil); err != nil {
		t.Errorf("the launch refuses the home agy writes for itself: %v", err)
	}
}

// openRecorder is a checkout's files recording each name opened.
type openRecorder struct {
	fs.ReadLinkFS
	opened *[]string
}

func (o openRecorder) Stat(name string) (fs.FileInfo, error) { return fs.Stat(o.ReadLinkFS, name) }

func (o openRecorder) Open(name string) (fs.File, error) {
	*o.opened = append(*o.opened, name)
	return o.ReadLinkFS.Open(name)
}

// A HOME ENTRY THAT IS NO REGULAR FILE REFUSES THE START, UNOPENED: a FIFO
// (as a device or a socket would) at an agents file, whatever its name, a
// hooks.json or an mcp_config.json is one agy may open and the launch cannot
// read, so the start is refused naming it, and the launch never opens what
// its stat found no regular file, a device's open acting on its own. Not
// parallel: it stands in for checkoutFiles.
//
// Mutations, each red: answer an agents entry that is no regular file as
// defining nothing; open what the stat found no regular file.
func TestAHomeEntryThatIsNoRegularFileRefusesTheStartUnopened(t *testing.T) {
	const agent = "cannot be read to tell whether it defines this run's own agent"
	for name, tc := range map[string]struct{ file, says string }{
		"agents file of the run's name": {".agents/agents/" + runAgent + ".md", agent},
		"another agents file":           {".gemini/config/agents/other.md", agent},
		"hooks":                         {".gemini/config/hooks.json", "holds no hooks the launch can read"},
		"servers":                       {"_agent/plugins/p/mcp_config.json", "holds no MCP servers the launch can read"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRun(t, map[string]string{filepath.Dir(tc.file) + "/": ""})
			fifo := filepath.Join(r.work, tc.file)
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			var opened []string
			prev := checkoutFiles
			t.Cleanup(func() { checkoutFiles = prev })
			checkoutFiles = func(root string) fs.ReadLinkFS { return openRecorder{prev(root), &opened} }
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			if refused == nil || refused.file != fifo || !strings.HasPrefix(refused.what, tc.says) {
				t.Errorf("the launch answered %v, want the home's %s refused: %s", err, tc.file, tc.says)
			}
			if slices.Contains(opened, tc.file) {
				t.Errorf("the launch opened %s, which its stat found a FIFO", tc.file)
			}
		})
	}
}
