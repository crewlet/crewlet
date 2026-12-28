package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/toolname"
)

// launchRepoConfig is a launch config's `repoConfig`, for a harness that loads
// a checkout's own config only as a root its run adds (Antigravity's
// `--add-dir`): the seat's trusts as the launch carried them
// (sandbox.RepoConfigLaunch: the harness, Unread, the trusted keys and
// digests, each granted Gitlet checkout's key by its directory); RuleMax, the
// most bytes of a rule file the harness keeps; Servers, Hooks and Agent, the
// names Crewlet keeps for its own and the run's; Home, the box home, judged
// first ([launchRepoConfig.checkHome]). The launch adds only a
// checkout whose config digests to a trusted digest of its key and declares
// or defines none of them ([launchRepoConfig.ownNames]), lists the rest that
// hold config ([repoConfigList]), and hands each checkout it does not add its
// instructions and skills ([handedForm]).
type launchRepoConfig struct {
	Harness repoconfig.Harness `json:"harness"`
	Unread  bool               `json:"unread,omitempty"`
	Trusted []launchTrust      `json:"trusted,omitempty"`
	Gitlet  map[string]string  `json:"gitlet,omitempty"`
	RuleMax int                `json:"ruleMax"`
	Servers []string           `json:"servers"`
	Hooks   []string           `json:"hooks"`
	Agent   string             `json:"agent"`
	Home    *launchHome        `json:"home"`
	Trusts  *launchTrusts      `json:"trusts,omitempty"`
	// OwnServers, Plugin, SignIn and TrustAdded are for a harness that starts
	// inside a trusted checkout alone ([launchRepoConfig.startInside]): Crewlet's own of
	// Servers, how the run's own plugins' names begin, the settings that decide where its
	// model calls go, and the record of the folder a start trusts.
	OwnServers []string      `json:"ownServers,omitempty"`
	Plugin     string        `json:"plugin,omitempty"`
	SignIn     *launchSignIn `json:"signIn,omitempty"`
	TrustAdded string        `json:"trustAdded,omitempty"`
	// markets are those the run's home knows, nil until they are read, and autoMode whether
	// it works in Claude Code's auto mode ([launchRepoConfig.readRun]).
	markets  *homeMarkets
	autoMode bool
}

// launchHome is the box home whose config the harness loads at every start:
// Dir, the home; Roots, the directories under it loaded as a config root (its
// files, agents and plugins, [handedForm]); Plugins, those whose plugins
// alone load; Agents, those whose agents alone load, their own and their
// plugins'; Servers, the run's own servers. Crewlet's own name is not among
// them: the home is the seat's own, which a repository is not.
type launchHome struct {
	Dir     string   `json:"dir"`
	Roots   []string `json:"roots"`
	Plugins []string `json:"plugins,omitempty"`
	Agents  []string `json:"agents,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

// launchTrust is one digest of one repository's config the seat trusts.
type launchTrust struct {
	RepoKey string `json:"repoKey"`
	Digest  string `json:"digest"`
}

// What a launch with a repoConfig writes under its state for the runner's
// script: the checkouts to add as roots, an absolute path a line, in hand
// order; and the rule files and skill copies it places where the harness loads
// its start directory's own (Antigravity: the run directory's `.agents`).
const (
	repoConfigRoots  = "roots"
	repoConfigRules  = "rules"
	repoConfigSkills = "skills"
)

// repoConfigList is the rule naming each checkout whose config did not load,
// and why; a handed rule is `<tag>-<n>.md`, so none takes its name.
const repoConfigList = "crewlet-repo-config.md"

// repoConfigListLeft is [repoConfigList] for a launch attempt that leaves the
// checkout the run would start in for the workspace, whose config then does not
// load either.
const repoConfigListLeft = "crewlet-repo-config-left.md"

// minRuleMax is the least RuleMax a launch takes: room for the list's opening
// and the line that ends one cut short, whatever the checkouts.
const minRuleMax = 1 << 10

// handedForm is how a harness takes what a launch hands a checkout it does
// not add: front, the frontmatter its rule files load under; unnamed, a skill
// copy keeping no frontmatter name; servers, the files under a config root
// whose `mcpServers` keys name the MCP servers it starts; hooks, those whose
// top-level keys name its hooks; and agents, those defining its agents.
// Antigravity CLI 1.5.30 loads a rule only with `trigger: always_on`
// ([agyRule]), lists a skill by its frontmatter's name over its directory's,
// keeping a ':' in the latter, so a copy is named `<tag>:<skill>` by its
// directory alone, and loads a root's and each plugin's servers, hooks and
// agents from these files (measured), each JSON one as jsonAs reads it by the
// pattern that found it, each agent named by its file or its `name:`.
type handedForm struct {
	front   string
	unnamed bool
	servers []string
	hooks   []string
	agents  []string
	jsonAs  func(pattern string, raw []byte) []byte
	// starts is a harness that starts in a checkout and gates it by a trust of
	// its own ([launchRepoConfig.startIn]) rather than by a root its run adds;
	// trustedSkills, the skill directories it reads there only once trusted.
	starts        bool
	trustedSkills []string
	// inside is a harness that loads all a checkout holds wherever it starts in
	// one, so its run starts there only where the seat trusts it ([startInside]),
	// and own, why a checkout may not load, in place of the names above.
	inside bool
	own    func(rc *launchRepoConfig, root string, plugins ownPlugins) (file, what string)
}

// handedForms is each harness whose repository config a launch gates.
var handedForms = map[repoconfig.Harness]handedForm{
	repoconfig.AntigravityCLI: {front: "trigger: always_on", unnamed: true,
		servers: []string{"mcp_config.json", "plugins/*/mcp_config.json"},
		hooks:   []string{"hooks.json", "plugins/*/hooks.json", "plugins/*/hooks/hooks.json"},
		agents:  []string{"agents/*", "plugins/*/agents/*"}, jsonAs: agyJSON},
	repoconfig.Copilot:    {starts: true, trustedSkills: []string{".copilot/skills"}},
	repoconfig.ClaudeCode: {inside: true, own: (*launchRepoConfig).claudeOwn},
}

// check refuses a repoConfig the launch cannot follow.
func (rc *launchRepoConfig) check() error {
	form, ok := handedForms[rc.Harness]
	if !ok {
		return fmt.Errorf("the launch config's repoConfig names the harness %q, none whose repository config "+
			"the helper gates", rc.Harness)
	}
	if rc.RuleMax < minRuleMax {
		return fmt.Errorf("the launch config's repoConfig ruleMax is %d, under the %d bytes its list needs",
			rc.RuleMax, minRuleMax)
	}
	if rc.Unread && len(rc.Trusted) > 0 {
		return errors.New("the launch config's repoConfig is unread yet names trusts")
	}
	if form.inside {
		if len(rc.Servers) == 0 || len(rc.OwnServers) == 0 || rc.Plugin == "" || rc.SignIn == nil || len(rc.SignIn.Env) == 0 ||
			!filepath.IsAbs(rc.TrustAdded) || rc.Trusts != nil || rc.Home != nil {
			return errors.New("the launch config's repoConfig names no servers, plugin or sign-in settings, which no " +
				"checkout the run starts in may take, or no record of the folder a start trusts, or names folders or a " +
				"home its harness does not gate by")
		}
		return nil
	}
	if form.starts {
		if rc.Trusts == nil || !filepath.IsAbs(rc.Trusts.File) || !filepath.IsAbs(rc.Trusts.Home) ||
			!filepath.IsAbs(rc.Trusts.Added) || rc.Trusts.Lock == "" || rc.Home != nil {
			return errors.New("the launch config's repoConfig names no file of the folders its harness trusts, no box " +
				"home or no record of the folder a start adds, each as an absolute path, or no lock of that file, or " +
				"names a home its harness does not hold to the run's own")
		}
		return nil
	}
	if len(rc.Servers) == 0 || len(rc.Hooks) == 0 || rc.Agent == "" {
		return errors.New("the launch config's repoConfig names no servers, hooks or agent, the names no " +
			"checkout it adds may declare")
	}
	if rc.Home == nil || !filepath.IsAbs(rc.Home.Dir) || len(rc.Home.Roots) == 0 {
		return errors.New("the launch config's repoConfig names no home, as an absolute dir with its config " +
			"roots, whose config the harness loads beside the checkouts'")
	}
	for _, dir := range slices.Concat(rc.Home.Roots, rc.Home.Plugins, rc.Home.Agents) {
		if dir == "." || !fs.ValidPath(dir) {
			return fmt.Errorf("the launch config's repoConfig home names %q, no directory under the home", dir)
		}
	}
	return nil
}

// homeRefusal is the home's file, by its full path, that declares or defines
// one of the run's own names, or cannot be read to tell: the run does not
// start.
type homeRefusal struct{ file, what string }

func (r *homeRefusal) Error() string {
	return fmt.Sprintf("the home's %q %s, so the run does not start: change it there", r.file, r.what)
}

// checkHome is a [homeRefusal] where the home's config names one of the run's
// own: a server of its name shadows the run's, a hook object of its name
// switches its hooks off (`{"<name>":{"enabled":false}}`), and an agent of
// its name stands in for the run's (measured on Antigravity CLI 1.5.30). It
// is read as a checkout's is ([checkoutFiles]), so no open waits on a FIFO a
// process in a reused box swapped in.
func (rc *launchRepoConfig) checkHome() error {
	h := rc.Home
	if h == nil {
		return nil
	}
	file, what := rc.ownNamesIn(checkoutFiles(h.Dir), h.Roots, h.Plugins, h.Agents, h.Servers)
	if file == "" {
		return nil
	}
	return &homeRefusal{file: filepath.Join(h.Dir, filepath.FromSlash(file)), what: what}
}

// handedSpec is spec as the launch hands the checkouts it does not add: their
// skills too, from each config root's `skills`, copied under state in the
// harness's form, none listed for removal (the runner remakes the state).
func (rc *launchRepoConfig) handedSpec(spec checkoutSpec, state string) checkoutSpec {
	spec.SkillDirs = nil
	for _, root := range repoconfig.Roots(rc.Harness) {
		spec.SkillDirs = append(spec.SkillDirs, skillDirSlot{Dir: root + "/skills"})
	}
	spec.Skills, spec.Copied = filepath.Join(state, repoConfigSkills), ""
	spec.Share = nil // a directory of the run's own
	spec.unnamed = handedForms[rc.Harness].unnamed
	return spec
}

// start decides which checkouts under work the harness adds, writes them and
// the list of the rest, and claims them, so no firing hands one: a root loads
// its own. It is the roots, by name. An earlier launch's rules and copies go
// first: the script places all it finds.
func (rc *launchRepoConfig) start(state, work string, first []string, gitlet string, stderr io.Writer) ([]string,
	error) {
	for _, dir := range []string{repoConfigRules, repoConfigSkills} {
		if err := os.RemoveAll(filepath.Join(state, dir)); err != nil {
			return nil, err
		}
	}
	roots, listed, err := rc.decide(work, first, gitlet, stderr)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(roots))
	for i, name := range roots {
		paths[i] = filepath.Join(work, name) + "\n"
	}
	if err = os.WriteFile(filepath.Join(state, repoConfigRoots), []byte(strings.Join(paths, "")), 0o600); err != nil {
		return nil, err
	}
	if len(roots) > 0 {
		if err = appendLines(filepath.Join(state, "handed"), roots); err != nil {
			return nil, err
		}
	}
	if rc.Unread {
		fmt.Fprintf(stderr, "notehelper: the seat's trusts in repositories' %s config could not be read, so no "+
			"checkout's config loads at this start\n", rc.Harness)
	}
	if list := rc.list(listed, ""); list != "" {
		return roots, rc.writeRule(state, repoConfigList, list)
	}
	return roots, nil
}

// decide is the checkouts under work whose config loads, in hand order
// ([checkoutNames]), and a line for each other holding config, under its
// checkout's label. A clone still running is neither: a firing hands it.
func (rc *launchRepoConfig) decide(work string, first []string, gitlet string, stderr io.Writer) (roots,
	listed []string, err error) {
	names, err := checkoutNames(work, first)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		root := filepath.Join(work, name)
		if !cloneFinished(root) {
			continue
		}
		loads, why := rc.loads(name, root, gitlet, stderr)
		switch {
		case loads:
			roots = append(roots, name)
		case why != "":
			listed = append(listed, "- `"+name+"` ("+root+"): "+why)
		}
	}
	return roots, listed, nil
}

// loads reports whether the checkout name, at root, loads its own config: it
// holds some, all of it a trust can cover, keyed ([launchRepoConfig.keyOf])
// and digested to a digest the seat trusts for that key, and declaring none
// of the run's own names ([launchRepoConfig.ownNames]); else why not, "" where
// it holds none or no trust was read. A trusted one refused for its names is
// named on stderr too, as a refusal of the home is ([launchRepoConfig.checkHome]).
func (rc *launchRepoConfig) loads(name, root, gitlet string, stderr io.Writer) (bool, string) {
	h := rc.Harness
	if rc.Unread {
		return false, ""
	}
	plugins := pluginsOf(root, h)
	files, err := repoconfig.Walk(checkoutFiles(root), h, plugins.roots...)
	if err == nil && len(files) == 0 {
		return false, ""
	}
	var digest string
	if err == nil {
		digest, err = repoconfig.Digest(h, files, plugins.roots...)
	}
	if err != nil {
		return false, fmt.Sprintf("no trust can cover its %s config: %s", h,
			strings.TrimPrefix(err.Error(), "repoconfig: "))
	}
	key, err := rc.keyOf(name, root, gitlet)
	if err != nil {
		return false, fmt.Sprintf("its %s config, at digest %s, cannot be trusted: %v", h, digest, err)
	}
	trusted, other := false, false
	for _, t := range rc.Trusted {
		if t.RepoKey == key {
			trusted, other = trusted || t.Digest == digest, true
		}
	}
	var why string
	if trusted {
		if file, what := rc.ownNames(root, plugins); file != "" {
			why = "its " + file + " " + what
			fmt.Fprintf(stderr, "notehelper: its %q %s, so the checkout %q loads none of its config at this start\n",
				file, what, name)
		}
	}
	switch {
	case trusted && why != "":
		return false, fmt.Sprintf("its %s config, at digest %s, is trusted but not loaded: %s", h, digest, why)
	case trusted:
		return true, ""
	case other:
		return false, fmt.Sprintf("its %s config is at digest %s, which none of its trusts names: it changed "+
			"since the seat trusted it", h, digest)
	}
	return false, fmt.Sprintf("its %s config, at digest %s, is not trusted", h, digest)
}

// pluginsOf is what the checkout at root brings h of plugins from folders of its own,
// none for a harness that loads none so ([repoconfig.Harness.PluginRoots]).
func pluginsOf(root string, h repoconfig.Harness) ownPlugins {
	if !h.PluginRoots() {
		return ownPlugins{}
	}
	return claudePlugins(root)
}

// ownNames is why the checkout at root may not load: file, a file in which
// the harness finds its servers, hooks or agents ([handedForm]), and what it
// does, declaring one of Servers among its `mcpServers` or one of Hooks among
// its top-level keys, shadowing Crewlet's own or the run's or switching them
// off, or defining Agent ([definesAgent]), or holding none this can read; ""
// for none. Only those keys count, never the name written anywhere else, as
// in a command or an environment.
func (rc *launchRepoConfig) ownNames(root string, plugins ownPlugins) (file, what string) {
	if own := handedForms[rc.Harness].own; own != nil {
		return own(rc, root, plugins)
	}
	return rc.ownNamesIn(checkoutFiles(root), repoconfig.Roots(rc.Harness), nil, nil, rc.Servers)
}

// ownNamesIn is [launchRepoConfig.ownNames] of the config fsys holds under
// roots, each a config root, plugins, each a directory whose plugins alone
// load, and agents, each one whose agents alone load, servers the server names
// none may declare.
func (rc *launchRepoConfig) ownNamesIn(fsys fs.FS, roots, plugins, agents, servers []string) (file, what string) {
	form := handedForms[rc.Harness]
	for _, c := range readPaths(fsys, roots, plugins, form.servers) {
		if what = declares(fsys, c, "an MCP server", "MCP servers", servers, form.jsonAs, serverKeys); what != "" {
			return c.path, what
		}
	}
	for _, c := range readPaths(fsys, roots, plugins, form.hooks) {
		if what = declares(fsys, c, "a hook", "hooks", rc.Hooks, form.jsonAs, objectKeys); what != "" {
			return c.path, what
		}
	}
	for _, c := range readPaths(fsys, slices.Concat(roots, agents), plugins, form.agents) {
		if what = rc.definesAgent(fsys, c); what != "" {
			return c.path, what
		}
	}
	return "", ""
}

// definesAgent is what the entry c of fsys does with the run's Agent:
// defines it, by its name `<Agent>.md` or a line `name: <Agent>`
// ([namesAgent]); or is no regular file, or one this cannot read, which the
// harness may read as one; "" for neither, and for one gone since its listing.
func (rc *launchRepoConfig) definesAgent(fsys fs.FS, c configPath) string {
	unread := "cannot be read to tell whether it defines this run's own agent"
	if !c.regular {
		return unread
	}
	if path.Base(c.path) == rc.Agent+".md" {
		return "defines an agent named " + rc.Agent + ", the name of this run's own agent"
	}
	file, err := fsys.Open(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(file, repoconfig.MaxBytes+1))
		_ = file.Close()
	}
	if err != nil || len(raw) > repoconfig.MaxBytes {
		return unread
	}
	for line := range strings.Lines(string(raw)) {
		if namesAgent(strings.TrimSuffix(line, "\n"), rc.Agent) {
			return "defines an agent named " + rc.Agent + ", the name of this run's own agent"
		}
	}
	return ""
}

// namesAgent reports whether line is `name:` and agent, the name between
// blanks and at most one quote on either side: grep -E's
// `^name:[[:space:]]*["']?<agent>["']?[[:space:]]*$`.
func namesAgent(line, agent string) bool {
	name, ok := strings.CutPrefix(line, "name:")
	name = strings.Trim(name, " \t\v\f\r")
	if name != "" && strings.ContainsRune(`"'`, rune(name[0])) {
		name = name[1:]
	}
	if name != "" && strings.ContainsRune(`"'`, rune(name[len(name)-1])) {
		name = name[:len(name)-1]
	}
	return ok && name == agent
}

// configPath is a config file's path, the [handedForm] pattern that found it
// (its role, which a directory's name cannot tell: a plugin may be named
// `hooks`), and whether its stat found a regular file: anything else (a FIFO,
// a device, a socket, or what could not be stat'd) is never opened, a
// device's open being able to act on its own, and is refused as unreadable.
// An open still waits on nothing ([checkoutFS]), for what is swapped in after
// the stat.
type configPath struct {
	path, pattern string
	regular       bool
}

// readPaths is each file of patterns under roots in fsys ([checkoutFS]), and
// of those under `plugins/` beneath plugins, by the path the harness reads it
// through, a linked directory followed: [repoconfig.Walk] has bounded every
// link inside a checkout's roots, and the file a link reaches is recorded
// under its own path, not the one the harness opens. Matched under fsys's
// root, whose name may hold a pattern's metacharacters; what is missing or a
// directory holds nothing.
func readPaths(fsys fs.FS, roots, plugins, patterns []string) []configPath {
	var out []configPath
	add := func(dir, pattern string) {
		matches, _ := fs.Glob(fsys, dir+"/"+pattern)
		for _, p := range matches {
			info, err := fs.Stat(fsys, p)
			if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
				continue
			}
			out = append(out, configPath{path: p, pattern: pattern, regular: err == nil && info.Mode().IsRegular()})
		}
	}
	for _, r := range roots {
		for _, pattern := range patterns {
			add(r, pattern)
		}
	}
	for _, r := range plugins {
		for _, pattern := range patterns {
			if strings.HasPrefix(pattern, "plugins/") {
				add(r, pattern)
			}
		}
	}
	return out
}

// declares is what the file c of fsys does with one of names among the keys
// keys reads of it, read as the harness parses it ([handedForm]'s jsonAs):
// declares it, or holds none this can read; "" for neither. A file that parses
// but holds no object declares nothing: the harness loads none of it, and the
// run's own servers and hooks still load (measured on Antigravity CLI 1.5.30:
// `null`, a string, an array), and so does one of nothing but blanks and
// comments, read as leniently as any harness reads them ([jwccAsJSON]). One
// that does not parse declares nothing unless it holds one of names as a
// string ([quotesName]): every form of that measured loaded nothing, but a
// form nobody measured may load.
func declares(fsys fs.FS, c configPath, kind, plural string, names []string, as func(string, []byte) []byte,
	keys func([]byte) ([]string, error)) string {
	err := errNotFileOrDir
	var file fs.File
	if c.regular {
		file, err = fsys.Open(c.path)
	}
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(file, repoconfig.MaxBytes+1))
		_ = file.Close()
	}
	if err == nil && len(raw) > repoconfig.MaxBytes {
		err = errors.New("past the bound a launch reads")
	}
	var declared []string
	if parsed := as(c.pattern, raw); err == nil && len(pastBlanks(bomless(raw))) == 0 {
		return ""
	} else if err == nil && !json.Valid(parsed) {
		if name := quotesName(raw, names); name != "" {
			return "is no JSON the launch can parse and names " + name + ", a name Crewlet keeps for its own"
		}
	} else if err == nil && bytes.TrimLeft(parsed, " \t\r\n")[0] == '{' {
		declared, err = keys(parsed)
	}
	if err != nil {
		return "holds no " + plural + " the launch can read to tell whether one takes a name Crewlet keeps " +
			"for its own"
	}
	for _, name := range names {
		if slices.Contains(declared, name) {
			return "declares " + kind + " named " + name + ", a name Crewlet keeps for its own"
		}
	}
	return ""
}

// quotesName is the first of names raw holds as a JSON string, its escapes
// decoded, or "". Raw does not parse, so which quote opens a string is
// unknown: a quote in a comment or between single quotes pairs the rest
// wrongly. So a string is read from EVERY double quote, each at most as long
// as a name with every byte escaped (`\uXXXX`) between its quotes, which keeps
// the work linear in raw and the memory one name long. Single quotes are no
// string to agy 1.5.30 (measured: a single-quoted key loads nothing).
func quotesName(raw []byte, names []string) string {
	longest := 0
	for _, name := range names {
		longest = max(longest, len(name))
	}
	if longest == 0 {
		return ""
	}
	buf := make([]byte, 0, longest)
	for i := bytes.IndexByte(raw, '"'); i >= 0; i = nextQuote(raw, i) {
		s, ok := stringAt(raw[i:min(len(raw), i+6*longest+2)], buf)
		for _, name := range names {
			if ok && string(s) == name {
				return name
			}
		}
	}
	return ""
}

// nextQuote is the index of the double quote after raw[i], -1 for none.
func nextQuote(raw []byte, i int) int {
	if next := bytes.IndexByte(raw[i+1:], '"'); next >= 0 {
		return i + 1 + next
	}
	return -1
}

// stringAt is the JSON string window opens with, decoded into buf, as
// encoding/json decodes it; ok false where it does not close within window,
// is no JSON string, or decodes past buf's capacity, the longest name, so it
// allocates nothing.
func stringAt(window, buf []byte) (s []byte, ok bool) {
	buf = buf[:0]
	for j := 1; j < len(window); j++ {
		switch c := window[j]; {
		case c == '"':
			return buf, true
		case c < 0x20 || len(buf) == cap(buf):
			return nil, false
		case c != '\\':
			buf = append(buf, c)
		case j+1 == len(window):
			return nil, false
		default:
			j++
			if r, ok := jsonEscapes[window[j]]; ok {
				buf = append(buf, r)
				continue
			}
			r, n := unicodeEscape(window[j-1:])
			if n == 0 || len(buf)+utf8.RuneLen(r) > cap(buf) {
				return nil, false
			}
			buf = utf8.AppendRune(buf, r)
			j += n - 2
		}
	}
	return nil, false
}

// jsonEscapes is each one-letter JSON escape and the byte it stands for.
var jsonEscapes = map[byte]byte{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r',
	't': '\t'}

// unicodeEscape is the rune a `\uXXXX` escape at the start of b stands for,
// a UTF-16 surrogate pair's two escapes read as one, and how many bytes it
// took; 0 for none. A lone surrogate is U+FFFD, as encoding/json reads it.
func unicodeEscape(b []byte) (rune, int) {
	hex := func(b []byte) (rune, bool) {
		if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
			return 0, false
		}
		var r rune
		for _, c := range b[2:6] {
			switch {
			case '0' <= c && c <= '9':
				r = r<<4 | rune(c-'0')
			case 'a' <= c|0x20 && c|0x20 <= 'f':
				r = r<<4 | rune(c|0x20-'a'+10)
			default:
				return 0, false
			}
		}
		return r, true
	}
	r, ok := hex(b)
	switch {
	case !ok:
		return 0, 0
	case !utf16.IsSurrogate(r):
		return r, 6
	}
	if r2, ok := hex(b[6:]); ok {
		if pair := utf16.DecodeRune(r, r2); pair != utf8.RuneError {
			return pair, 12
		}
	}
	return utf8.RuneError, 6
}

// agyJSON is the JSON Antigravity CLI 1.5.30 parses of a file the [handedForm]
// pattern found (measured, testdata/agy/1.5.30/home-config.txt): a root's or
// a plugin's hooks.json plain, past a byte order mark, so one with a comment
// or a trailing comma loads none of its hooks; any other as [jwccAsJSON]. No
// plugin's hooks/hooks.json was seen to load in any form, so it is read the
// more leniently: reading more refuses more.
func agyJSON(pattern string, raw []byte) []byte {
	if pattern == "hooks.json" || pattern == "plugins/*/hooks.json" {
		return bomless(raw)
	}
	return jwccAsJSON(raw)
}

// bomless is raw without a leading UTF-8 byte order mark.
func bomless(raw []byte) []byte { return bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")) }

// jwccAsJSON is raw read as JSON with comments and commas (JWCC), as
// Antigravity CLI 1.5.30 reads an mcp_config.json (measured: a `//` or
// `/* */` comment and a trailing comma load its servers; a `#` comment, an
// unquoted or single-quoted key, an unclosed `/*`, a doubled comma and
// trailing text load none; a `//` comment runs to a line feed, past a CR,
// U+2028, U+2029, NEL, FF or VT), as plain JSON: bomless, each comment a
// blank and each comma before a closing `}` or `]` dropped, a string's
// content kept. What is no JWCC stays no JSON.
func jwccAsJSON(raw []byte) []byte {
	raw = bomless(raw)
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '"':
			end := stringEnd(raw, i)
			out = append(out, raw[i:end]...)
			i = end - 1
		case c == '/' && i+1 < len(raw) && raw[i+1] == '/':
			for i+1 < len(raw) && raw[i+1] != '\n' {
				i++
			}
			out = append(out, ' ')
		case c == '/' && i+1 < len(raw) && raw[i+1] == '*':
			end := bytes.Index(raw[i+2:], []byte("*/"))
			if end < 0 {
				return append(out, raw[i:]...)
			}
			out = append(out, ' ')
			i += 2 + end + 1
		case c == ',' && closes(raw[i+1:]):
		default:
			out = append(out, c)
		}
	}
	return out
}

// stringEnd is the index past the JSON string starting at raw[i], len(raw)
// for one never closed.
func stringEnd(raw []byte, i int) int {
	for j := i + 1; j < len(raw); j++ {
		switch raw[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(raw)
}

// closes reports whether rest, past blanks and JWCC comments, starts with a
// closing `}` or `]`, so the comma before it trails.
func closes(rest []byte) bool {
	rest = pastBlanks(rest)
	return len(rest) > 0 && (rest[0] == '}' || rest[0] == ']')
}

// pastBlanks is rest past its JSON blanks and its JWCC comments, each `//`
// one ended where [jwccAsJSON] ends it: empty where nothing else follows,
// from the `/*` of a comment never closed, which no JWCC holds.
func pastBlanks(rest []byte) []byte {
	for len(rest) > 0 {
		switch {
		case bytes.IndexByte([]byte(" \t\r\n"), rest[0]) >= 0:
			rest = rest[1:]
		case bytes.HasPrefix(rest, []byte("//")):
			end := bytes.IndexByte(rest, '\n')
			if end < 0 {
				return nil
			}
			rest = rest[end:]
		case bytes.HasPrefix(rest, []byte("/*")):
			end := bytes.Index(rest[2:], []byte("*/"))
			if end < 0 {
				return rest
			}
			rest = rest[2+end+2:]
		default:
			return rest
		}
	}
	return rest
}

// objectKeys is every key of the JSON object raw, a key given twice listed
// twice, so a name counts whichever copy the harness keeps.
func objectKeys(raw []byte) ([]string, error) {
	members, err := objectMembers(raw)
	keys := make([]string, len(members))
	for i, m := range members {
		keys[i] = m.key
	}
	return keys, err
}

// serverKeys is every key of each `mcpServers` object in the JSON object raw,
// that key matched in any case and given any number of times, as a decoder
// into a struct takes it; a null one declares none.
func serverKeys(raw []byte) ([]string, error) {
	members, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, m := range members {
		if !strings.EqualFold(m.key, "mcpServers") || string(m.value) == "null" {
			continue
		}
		servers, serr := objectKeys(m.value)
		if serr != nil {
			return nil, serr
		}
		keys = append(keys, servers...)
	}
	return keys, nil
}

// jsonMember is one key of a JSON object and its value.
type jsonMember struct {
	key   string
	value json.RawMessage
}

// objectMembers is each member of the JSON object raw in order, duplicates
// kept; raw holding anything else, or more after it, is an error.
func objectMembers(raw []byte) ([]jsonMember, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.Join(errors.New("not a JSON object"), err)
	}
	var members []jsonMember
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("a JSON object's key is no string")
		}
		m := jsonMember{key: key}
		if err = dec.Decode(&m.value); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more follows the JSON object")
	}
	return members, nil
}

// keyOf is the key a trust in the checkout name, at root, is filed under:
// the grant's for a Gitlet repository the run was granted, by the directory
// the launch named; else its origin's ([repoconfig.RemoteKey]), unless that
// is a clone of this company's Gitlet (under gitlet), which the run was not
// granted and the tool keys by an id only a grant carries.
func (rc *launchRepoConfig) keyOf(name, root, gitlet string) (string, error) {
	if key, ok := rc.Gitlet[name]; ok {
		return key, nil
	}
	gitDir, ok := gitDirOf(root)
	if !ok {
		return "", errors.New("it names no git directory")
	}
	origin, ok := gitConfig(gitDir, "remote", "origin", "url")
	if !ok || origin == "" {
		return "", errors.New("it has no origin remote to name its repository by")
	}
	key, err := repoconfig.RemoteKey(origin)
	if err != nil {
		return "", fmt.Errorf("its origin remote names no repository a trust can: %s",
			strings.TrimPrefix(err.Error(), "repoconfig: "))
	}
	if _, under := gitletName(key, gitlet); under {
		return "", errors.New("it is a clone of this company's Gitlet the run was not granted; check it out " +
			"with " + toolname.CodeCheckout)
	}
	return key, nil
}

// list is the rule naming listed, within RuleMax: the lines that fit, then
// one counting the rest; "" where nothing is listed and the trusts were read.
// Where they were not, it names loaded, the one checkout whose config loads all
// the same, by the home's own trust, "" for none.
// The lines quote what the repositories wrote (a checkout's name, a file's
// path, a link's target), so they are fenced as a repository's words
// (ADR-0040) under a token minted for this list, which no line can close.
func (rc *launchRepoConfig) list(listed []string, loaded string) string {
	front := rc.front()
	if rc.Unread && loaded != "" {
		return front + fmt.Sprintf("Your seat's trusts in repositories' %s config could not be read at this "+
			"start, so of your checkouts' only `%s`'s loaded, which the home's own settings trust: each other loads "+
			"at a start that reads its trust.\n", rc.Harness, loaded)
	}
	if rc.Unread {
		return front + fmt.Sprintf("Your seat's trusts in repositories' %s config could not be read at this "+
			"start, so no checkout's config loaded: each loads at a start that reads its trust.\n", rc.Harness)
	}
	if len(listed) == 0 {
		return ""
	}
	head := front + fmt.Sprintf("These checkouts' own %s config did not load at this start, each line under "+
		"the checkout it is about, fenced as the repositories' words:\n\n", rc.Harness)
	label, boundary := provenance.Repository(provenance.SourceRepoFile), provenance.NewBoundary()
	more := func(n int) string {
		return "- and " + strconv.Itoa(n) + " more, past what one rule holds\n"
	}
	kept := 0
	for ; kept < len(listed); kept++ {
		need := len(head) + len(label.Fence(boundary, strings.Join(listed[:kept+1], "\n"))) + 1
		if rest := len(listed) - kept - 1; rest > 0 {
			need += len(more(rest))
		}
		if need > rc.RuleMax {
			break
		}
	}
	out := head
	if kept > 0 {
		out += label.Fence(boundary, strings.Join(listed[:kept], "\n")) + "\n"
	}
	if kept < len(listed) {
		out += more(len(listed) - kept)
	}
	return out
}

// handRules writes each handed checkout's instruction files as rule files
// under state's [repoConfigRules], `<tag>-<n>.md`, its tag as its skill
// copies' ([checkoutTags], the roots' taken first, as [handCheckouts] takes
// them): each file whole under a line naming the checkout and the file; one
// that would pass RuleMax, which the harness would keep only part of, named
// for the model to read instead, said.
func (rc *launchRepoConfig) handRules(state string, roots []string, handed []handedCheckout, reserved []string,
	said *skips) error {
	tags := newCheckoutTags(reserved)
	for _, name := range roots {
		tags.take(name)
	}
	for _, h := range handed {
		tag := tags.peek(h.name)
		tags.take(h.name)
		for i, p := range h.parts {
			label := "The instructions of the repository checked out as `" + h.name + "` (" + h.root + "), from " +
				p.path
			rule := rc.front() + label + ":\n\n" + p.text + "\n"
			if p.unread || len(rule) > rc.RuleMax {
				said.say("the instructions in %s are named, not handed: whole they pass the %d bytes %s keeps of a "+
					"rule", p.path, rc.RuleMax, rc.Harness)
				rule = rc.front() + label + ", are not handed here, as whole they pass what one rule holds: read " +
					"that file for them.\n"
			}
			if err := rc.writeRule(state, tag+"-"+strconv.Itoa(i+1)+".md", rule); err != nil {
				return err
			}
		}
	}
	return nil
}

// front is the frontmatter a rule file of the harness's loads under, "" for
// a harness that needs none.
func (rc *launchRepoConfig) front() string {
	front := handedForms[rc.Harness].front
	if front == "" {
		return ""
	}
	return "---\n" + front + "\n---\n"
}

// writeRule writes text as the rule file name under state's [repoConfigRules].
func (rc *launchRepoConfig) writeRule(state, name, text string) error {
	dir := filepath.Join(state, repoConfigRules)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
}
