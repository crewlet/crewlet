package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/toolname"
)

// launchRepoConfig is a launch config's `repoConfig`, for a harness that loads
// a checkout's own config only as a root its run adds (Antigravity's
// `--add-dir`): the seat's trusts as the launch carried them
// (sandbox.RepoConfigLaunch: the harness, Unread, the trusted keys and
// digests, each granted Gitlet checkout's key by its directory); RuleMax, the
// most bytes of a rule file the harness keeps; Refused, a file the runner's
// guard writes first, `<checkout>\t<why>` a line for each whose config names
// the run's own names; OwnServer, the MCP server name Crewlet keeps for its
// own. The launch adds only a checkout whose config digests to a trusted
// digest of its key and declares no OwnServer ([repoConfigRoots]), lists the
// rest that hold config ([repoConfigList]), and hands each checkout it does
// not add its instructions and skills ([handedForm]).
type launchRepoConfig struct {
	Harness   repoconfig.Harness `json:"harness"`
	Unread    bool               `json:"unread,omitempty"`
	Trusted   []launchTrust      `json:"trusted,omitempty"`
	Gitlet    map[string]string  `json:"gitlet,omitempty"`
	RuleMax   int                `json:"ruleMax"`
	Refused   string             `json:"refused,omitempty"`
	OwnServer string             `json:"ownServer"`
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

// minRuleMax is the least RuleMax a launch takes: room for the list's opening
// and the line that ends one cut short, whatever the checkouts.
const minRuleMax = 1 << 10

// maxRefused bounds the guard's Refused file: a line a checkout, each naming
// a file and a name, far past any home's checkouts.
const maxRefused = 1 << 20

// handedForm is how a harness takes what a launch hands a checkout it does
// not add: front, the frontmatter its rule files load under; unnamed, a skill
// copy keeping no frontmatter name; and servers, the files under a config
// root whose `mcpServers` keys name the MCP servers it starts. Antigravity
// CLI 1.5.30 loads a rule only with `trigger: always_on` ([agyRule]), lists a
// skill by its frontmatter's name over its directory's, keeping a ':' in the
// latter, so a copy is named `<tag>:<skill>` by its directory alone, and
// starts a root's and each plugin's mcp_config.json servers (measured).
type handedForm struct {
	front   string
	unnamed bool
	servers []string
}

// handedForms is each harness whose repository config a launch gates.
var handedForms = map[repoconfig.Harness]handedForm{
	repoconfig.AntigravityCLI: {front: "trigger: always_on", unnamed: true,
		servers: []string{"mcp_config.json", "plugins/*/mcp_config.json"}},
}

// check refuses a repoConfig the launch cannot follow.
func (rc *launchRepoConfig) check() error {
	if _, ok := handedForms[rc.Harness]; !ok {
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
	if rc.OwnServer == "" {
		return errors.New("the launch config's repoConfig names no ownServer, the MCP server name no checkout " +
			"it adds may declare")
	}
	return nil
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
	if list := rc.list(listed); list != "" {
		return roots, rc.writeRule(state, repoConfigList, list)
	}
	return roots, nil
}

// decide is the checkouts under work whose config loads, in hand order
// ([checkoutNames]), and a line for each other holding config, under its
// checkout's label. A clone still running is neither: a firing hands it.
func (rc *launchRepoConfig) decide(work string, first []string, gitlet string, stderr io.Writer) (roots,
	listed []string, err error) {
	refused, err := rc.refusals()
	if err != nil {
		return nil, nil, err
	}
	names, err := checkoutNames(work, first)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		root := filepath.Join(work, name)
		if !cloneFinished(root) {
			continue
		}
		loads, why := rc.loads(name, root, gitlet, refused, stderr)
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
// and digested to a digest the seat trusts for that key, and no guard refused
// it; else why not, "" where it holds none or no trust was read. A trusted
// one refused for its servers is named on stderr too, as the runner's guard
// names its own refusals.
func (rc *launchRepoConfig) loads(name, root, gitlet string, refused map[string]string, stderr io.Writer) (bool,
	string) {
	h := rc.Harness
	if rc.Unread {
		return false, ""
	}
	files, err := repoconfig.Walk(os.DirFS(root).(fs.ReadLinkFS), h)
	if err == nil && len(files) == 0 {
		return false, ""
	}
	var digest string
	if err == nil {
		digest, err = repoconfig.Digest(h, files)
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
	why, guarded := refused[name]
	if trusted && !guarded {
		why = rc.ownServer(root, files)
		if guarded = why != ""; guarded {
			fmt.Fprintf(stderr, "notehelper: %s, so the checkout %s loads none of its config at this start\n", why,
				name)
		}
	}
	switch {
	case trusted && guarded:
		return false, fmt.Sprintf("its %s config, at digest %s, is trusted but not loaded: %s", h, digest, why)
	case trusted:
		return true, ""
	case other:
		return false, fmt.Sprintf("its %s config is at digest %s, which none of its trusts names: it changed "+
			"since the seat trusted it", h, digest)
	}
	return false, fmt.Sprintf("its %s config, at digest %s, is not trusted", h, digest)
}

// ownServer is why the checkout at root may not load: a file of files in
// which the harness finds its servers ([handedForm]) declares OwnServer among
// its `mcpServers`, shadowing Crewlet's own, or holds no servers this can
// read; "" for neither. Only the keys of `mcpServers` count, never the name
// written anywhere else, as in a server's command or environment.
func (rc *launchRepoConfig) ownServer(root string, files []repoconfig.File) string {
	for _, f := range files {
		if !rc.namesServers(f.Path) {
			continue
		}
		var servers struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		raw, err := readBounded(filepath.Join(root, filepath.FromSlash(f.Path)), repoconfig.MaxBytes)
		if err == nil {
			err = json.Unmarshal(raw, &servers)
		}
		if err != nil {
			return fmt.Sprintf("its %s holds no MCP servers the launch can read, so it cannot tell whether "+
				"one is named %s, a name Crewlet keeps for its own", f.Path, rc.OwnServer)
		}
		if _, ok := servers.MCPServers[rc.OwnServer]; ok {
			return fmt.Sprintf("its %s declares an MCP server named %s, a name Crewlet keeps for its own",
				f.Path, rc.OwnServer)
		}
	}
	return ""
}

// namesServers reports whether p, a checkout-relative path, is a file the
// harness finds its servers in, under any of its config roots.
func (rc *launchRepoConfig) namesServers(p string) bool {
	for _, root := range repoconfig.Roots(rc.Harness) {
		for _, pattern := range handedForms[rc.Harness].servers {
			if ok, _ := path.Match(root+"/"+pattern, p); ok {
				return true
			}
		}
	}
	return false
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

// refusals is the guard's Refused file, why by checkout name; none where the
// runner names no file or its guard wrote none. A file past [maxRefused] is
// refused whole, so no refusal is dropped unread.
func (rc *launchRepoConfig) refusals() (map[string]string, error) {
	out := map[string]string{}
	if rc.Refused == "" {
		return out, nil
	}
	raw, err := readBounded(rc.Refused, maxRefused+1)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("the guard's refusals: %w", err)
	case len(raw) > maxRefused:
		return nil, fmt.Errorf("the guard's refusals, %s, pass %d bytes", rc.Refused, maxRefused)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		name, why, _ := strings.Cut(line, "\t")
		if name == "" {
			continue
		}
		if why = strings.TrimSpace(why); why == "" {
			why = "its config names one of the run's own names"
		}
		if _, ok := out[name]; !ok {
			out[name] = why
		}
	}
	return out, nil
}

// list is the rule naming listed, within RuleMax: the lines that fit, then
// one counting the rest; "" where nothing is listed and the trusts were read.
// The lines quote what the repositories wrote (a checkout's name, a file's
// path, a link's target), so they are fenced as a repository's words
// (ADR-0040) under a token minted for this list, which no line can close.
func (rc *launchRepoConfig) list(listed []string) string {
	front := rc.front()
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

// front is the frontmatter a rule file of the harness's loads under.
func (rc *launchRepoConfig) front() string {
	return "---\n" + handedForms[rc.Harness].front + "\n---\n"
}

// writeRule writes text as the rule file name under state's [repoConfigRules].
func (rc *launchRepoConfig) writeRule(state, name, text string) error {
	dir := filepath.Join(state, repoConfigRules)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
}
