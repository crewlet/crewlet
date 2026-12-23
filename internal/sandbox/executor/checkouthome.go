package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// checkoutHome is where a runner handing the checkouts below its working
// directory their instructions and skills through the note helper's core
// (internal/notehelper's "Checkouts in the workspace") keeps them:
// the helper, its state and launch config ([checkoutSpec]); the home
// instruction file the harness reads (agents: the first candidate that exists,
// else the first; none for a harness whose home file is never held, its
// sections read where they are written), the home's own held beside it (held),
// the helper's sections (sections); the skills directory copies go into, each
// built in state/staging ([checkoutHome.staging]), with the list the run's end
// removes; for a gated spec, gateCmd, writing what checkout-launch reads, and
// sayWaits, adding to the skip log what still waits as the run ends.
type checkoutHome struct {
	state, helper, launch string
	agents                []string
	agentsFrom            string
	held, sections        string
	box                   string // [Paths.Box]
	skills, copied        string
	skillsOwn             bool // skills is the run's own, never a directory of the home's others may link to
	gateCmd, sayWaits     string
	// fallback lists, a path a line, the files a harness loads in the home
	// file's absence (Muse's foreign rules), the first opening the file the
	// run makes; homeText keeps the text that file opens with.
	fallback, homeText string
	// listFrom is the shell writing agentsFrom, run by the script before the
	// gate and by the launch's check ([checkoutHome.homeFile]); holdsFrom the
	// oldest release whose script holds the home file, "" for every one.
	listFrom, holdsFrom string
	// own is the run's own instructions, written ahead of the home's
	// (Copilot's share its one file), "" for none.
	own string
}

// checkoutHolder is a runner that hands the checkouts below its run's start
// directory what its harness would load at their roots ([checkoutHome]).
type checkoutHolder interface {
	checkoutHome(paths Paths) checkoutHome
}

// gateFile is where [checkoutHome]'s gateCmd writes the gate
// checkout-launch reads: in the state, remade by every run.
func (h checkoutHome) gateFile() string { return h.state + "/gate.json" }

// holdsHome reports whether h writes a home instruction file: from its
// candidates, or from the file the script lists them in at run time
// (agentsFrom, a path a line, for a harness whose file names a setting
// decides: Qwen Code's context.fileName).
func (h checkoutHome) holdsHome() bool { return len(h.agents) > 0 || h.agentsFrom != "" }

// homeHoldable refuses a launch whose script would hold a home instruction
// file ([checkoutHome.holdHome]) no run could, before it starts, nothing of it
// held ([sandbox.HomeFiles.Holdable]). One closed to writes is no reason: a run
// that adds nothing to it leaves it as it is ([heldBack]), and one that would
// says so itself ([checkoutHome.compose]). Nothing is refused where the box's
// release holds no home file.
func (r *Runner) homeHoldable(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths) error {
	c, ok := r.harness.(checkoutHolder)
	if !ok {
		return nil
	}
	h := c.checkoutHome(paths)
	live, err := h.homeFile(ctx, box, req, paths)
	if err != nil || live == "" {
		return err
	}
	refused := sandbox.HomeHoldable(ctx, box, live)
	if refused == nil {
		return nil
	}
	if carries, ok := r.harness.(carrier); ok && h.holdsFrom != "" {
		release, silent, err := r.boxRelease(ctx, box, carries)
		if err == nil && silent == "" && !releaseAtLeast(release, h.holdsFrom) {
			return nil
		}
	}
	return fmt.Errorf("executor: the box home's %s cannot be held and put back: %w", live, refused)
}

// homeFile is the home instruction file the run's script will hold
// ([checkoutHome.holdHome]): its first candidate that exists, else its first;
// "" for none, or for a list the box cannot write, which the script then says
// in its own words.
func (h checkoutHome) homeFile(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest,
	paths Paths) (string, error) {
	var candidates string
	switch {
	case h.agentsFrom != "":
		candidates = `PATH=` + shellword.Quote(paths.BinDir()) + `:"$PATH"; export PATH; { ` + h.listFrom +
			`; } > /dev/null 2>&1 || exit 0; cat ` + shellword.Quote(h.agentsFrom)
	case len(h.agents) == 0:
		return "", nil
	case len(h.agents) == 1:
		return h.agents[0], nil
	default:
		candidates = `printf '%s\n' ` + shellQuoteAll(h.agents)
	}
	// A LOGIN SHELL WITH THE RUN'S ENVIRONMENT, as the run's wrapper starts it
	// ([codexGuard]).
	res, err := box.Exec(ctx, "sh -lc "+shellword.Quote(`{ `+candidates+`; } | { rf=; while IFS= read -r rc; do `+
		`[ -n "$rf" ] || rf=$rc; [ ! -e "$rc" ] || { rf=$rc; break; }; done; printf '%s%s\n' `+homeHoldMark+` "$rf"; }`),
		sandbox.ExecOptions{Env: req.Env, TimeoutSec: harnessVersionWait.Seconds()})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return "", fmt.Errorf("executor: asking the box which home instruction file the run holds: %w", err)
	}
	// AFTER THE MARK, as a login shell's profile may print too.
	_, live, _ := strings.Cut(res.Stdout, homeHoldMark)
	return strings.TrimSuffix(live, "\n"), nil
}

// homeHoldMark comes before the file [checkoutHome.homeFile]'s ask names.
const homeHoldMark = "crewlet-home-hold:"

// heldLive marks which of several home instruction files a run holds
// (held+heldLive names it), so the put-back restores the one that existed,
// or removes the one the run made, whichever the next run would choose.
const heldLive = ".live"

// heldMade names the topmost directory the gate made for the home file
// (held+heldMade), written before it makes it, so the put-back, this run's or
// a killed run's next, removes what it made and nothing the home had.
const heldMade = ".made"

// staging is where the helper builds a checkout's skill before one rename
// moves it into the skills directory (internal/notehelper's stagingDir):
// under the run's state, outside every skills directory, which Grok Build
// 1.0 and Hermes Agent 0.23.4 list a dot directory under (measured), and on
// its filesystem, both under the box's one home. The gate removes it with the
// state, and restore after the harness stops, whatever a killed firing left.
func (h checkoutHome) staging() string { return h.state + "/staging" }

// siblingStagings begins the name of the staging beside the skills
// directory's real path a box's helper builds copies in when the state is on
// another filesystem than the skills (internal/notehelper's
// checkoutSpec.Staging), the box's id after it: several boxes' homes may link
// their skills to one directory, so no two build in one place.
const siblingStagings = ".crewlet-staging-skills."

// stagingRecord, after the state's path, names the file holding the path of
// the sibling staging the run builds in (internal/notehelper's stagingRecord),
// which the run's script keeps live ([heldRefresh]).
const stagingRecord = ".staging"

// removeSiblingStaging is the shell removing what a firing of this box left
// in its sibling staging ([siblingStagings]) and its record, and every other
// box's whose lease lapsed: its script touches it as it does a shared hold's
// entry ([heldRefresh], [heldLapseSeconds]), so one touched since is being
// built in. Now is the directory's own time ([heldNow]), and a time that
// cannot be read removes nothing. A lapsed one is
// renamed before it is removed, so a run that only stalled past its lease
// finds its copy gone and moves no half of it into place. Nothing where the
// skills directory is not there.
func (h checkoutHome) removeSiblingStaging() string {
	if h.skills == "" {
		return ":"
	}
	return fmt.Sprintf(`{ rm -rf %[1]s; rs=$(cd -P %[2]s 2> /dev/null && cd .. && pwd -P) && { rm -rf "$rs"/%[3]s; %[8]s; `+
		`for rsf in "$rs"/%[4]s*; do [ -d "$rsf" ] && [ ! -L "$rsf" ] || continue; %[5]s; `+
		`%[6]s; [ "$hrg" -ge %[7]d ] || continue; `+
		`mv "$rsf" "$rsf.gone" 2> /dev/null && rm -rf "$rsf.gone"; done; }; } || :`,
		shellword.Quote(h.state+stagingRecord), shellword.Quote(h.skills), shellword.Quote(siblingStagings+h.box),
		siblingStagings, heldTime(`"$rsf"`), heldAge, heldLapseSeconds, heldNow(`"$rs"/`+shellword.Quote(siblingStagings+h.box+".now")))
}

// checkoutSpec is what a runner's harness reads from a checkout's root, for
// [checkoutHome.launchConfig]: Instructions, the slots ([checkoutSlot]);
// Limit, the harness's own bound in bytes on a checkout's instructions, nil
// for none; SkillDirs ([checkoutSkillDir]); NestedSkillsOnly where the nested
// adapter hands skills alone; ImportInstructions where the harness reads them
// itself, each an `@<absolute path>` import, Limit not applying (Claude Code,
// measured on 2.1.310 and 2.1.330; Qwen Code imports no absolute path from a
// home file, measured on 0.28.4); SkillSep, what joins a copy's repository and
// skill, "" for `:`; FiringLimit, a firing's bound in bytes, nil for none;
// Gated where the harness's own code answers (internal/notehelper's
// checkoutGate); Budget, the bound the sections share with the run's own text,
// nil for none.
type checkoutSpec struct {
	Instructions       []checkoutSlot
	Limit              *int
	FiringLimit        *int
	SkillDirs          []checkoutSkillDir
	NestedSkillsOnly   bool
	ImportInstructions bool
	SkillSep           checkoutSkillSep
	Gated              bool
	Budget             *checkoutBudget
	// ListedAs and HomeSkills are the helper's ("grok", Grok Build's listing
	// rule; "kimi", Kimi Code's; "opencode", OpenCode's; "muse", Muse Code's).
	ListedAs   string
	HomeSkills []checkoutSkillDir
	// Skipped is lines for the run's skip log.
	Skipped []string
	// Reserved is the tags no checkout takes beside the seats' namespace: a
	// prefix the harness refuses a skill's name under.
	Reserved []string
	// RepoConfig is, for a harness that loads a checkout's own config only as
	// a root its run adds, which the launch may add; nil for every other.
	RepoConfig *checkoutRepoConfig
}

// checkoutRepoConfig is the helper's launchRepoConfig: the seat's trusts for
// Harness as the launch handed them (sandbox.RepoConfigLaunch), Unread where
// it handed none; RuleMax, the most bytes of a rule file the harness keeps;
// Servers, Hooks and Agent, the MCP server, hook and agent names Crewlet
// keeps for its own and the run's, which no added checkout may declare; Home,
// the box home, whose config naming the run's own refuses the start.
type checkoutRepoConfig struct {
	Harness repoconfig.Harness `json:"harness"`
	Unread  bool               `json:"unread,omitempty"`
	Trusted []checkoutTrust    `json:"trusted,omitempty"`
	Gitlet  map[string]string  `json:"gitlet,omitempty"`
	RuleMax int                `json:"ruleMax"`
	Servers []string           `json:"servers"`
	Hooks   []string           `json:"hooks"`
	Agent   string             `json:"agent"`
	Home    *checkoutRepoHome  `json:"home"`
	// Trusts is, for a harness that starts in a checkout, the folders it
	// trusts, in place of Servers, Hooks, Agent and Home.
	Trusts *checkoutRepoTrusts `json:"trusts,omitempty"`
}

// repoConfigInstruction is what a run of h is told of its checkouts' own
// config, what it holds (kinds) and what an untrusted one still brings and
// where this start's list of them is (until): how to trust one with the note
// helper at helper, and what no trust can cover and why ([repoconfig.Walk]).
func repoConfigInstruction(h repoconfig.Harness, helper, kinds, until string) string {
	var dirs []words.Said
	for _, d := range repoconfig.Roots(h) {
		dirs = append(dirs, words.Said("`"+d+"`"))
	}
	return "## Your repositories' own config\n\nA checkout's own config (every file under its " + words.And(dirs) +
		": " + kinds + ") loads only at a digest your seat trusts, from the start after you trust it; " + until +
		". To trust one, read its files first, then run `" + helper + " -adapter repo-config -harness " + string(h) +
		" -dir <checkout>` in the shell and pass what it prints, with why you trust it, to `" +
		toolname.TrustRepositoryConfig + "`. The digest covers every file as you read it, so a file changed since " +
		"loads nothing until you trust it again. No trust can cover a config holding a link that is absolute, " +
		"leaves those directories or follows more than 40 links, a pipe, device or socket, or a path that is not " +
		"UTF-8, which its digest could not stand for as you read it, nor one past " +
		fmt.Sprintf("%d files or %d MiB", repoconfig.MaxFiles, repoconfig.MaxBytes>>20) + ", which every start " +
		"would pay to check. A Gitlet repository you cloned in the shell, under any URL, cannot be trusted until " +
		"you check it out with `" + toolname.CodeCheckout + "`."
}

// checkoutRepoTrusts is the helper's launchTrusts: File, where the harness
// keeps the folders it trusts; Person, whether the file is a person's own, so
// that what it lists outside the workspace stays ([sandbox.RunRequest.Placement]);
// Home, the box's, outside which the file may be anybody's; Added, where a start
// records the folder it adds to such a file ([Paths.CopilotTrustAdded]); and Lock,
// the shell that holds the file's lock ([copilotTrustLock]).
type checkoutRepoTrusts struct {
	File   string `json:"file"`
	Person bool   `json:"person,omitempty"`
	Home   string `json:"home"`
	Added  string `json:"added"`
	Lock   string `json:"lock"`
}

// read fills rc's trusts from the launch's, unread where it handed none or
// handed a read for another harness, so no checkout loads on a read that is
// not this harness's.
func (rc *checkoutRepoConfig) read(in *sandbox.RepoConfigLaunch) *checkoutRepoConfig {
	if rc.Unread = in == nil || in.Harness != rc.Harness || in.Unread; rc.Unread {
		return rc
	}
	rc.Gitlet = in.Gitlet
	for _, t := range in.Trusted {
		rc.Trusted = append(rc.Trusted, checkoutTrust{RepoKey: t.RepoKey, Digest: t.Digest})
	}
	return rc
}

// checkoutRepoHome is the helper's launchHome: Dir, the box home; Roots, the
// directories under it the harness loads as a config root; Plugins, those
// whose plugins alone it loads; Servers, the run's own servers.
type checkoutRepoHome struct {
	Dir     string   `json:"dir"`
	Roots   []string `json:"roots"`
	Plugins []string `json:"plugins,omitempty"`
	Agents  []string `json:"agents,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

// checkoutTrust is one trusted digest of one repository's config.
type checkoutTrust struct {
	RepoKey string `json:"repoKey"`
	Digest  string `json:"digest"`
}

// checkoutBudget is the bound a launch's sections share with the text the
// harness reads beside them (internal/notehelper's launchBudget): Form,
// whose count applies; Own, the file of the run's own text; Bytes, the bound.
type checkoutBudget struct {
	Form  string `json:"form"`
	Own   string `json:"own"`
	Bytes int    `json:"bytes"`
}

// checkoutSkillSep is what joins a copy's repository and skill (the helper's
// skillSep).
type checkoutSkillSep string

// checkoutSkillSepHyphen joins them for Qwen Code, whose runner names its own
// skills so.
const checkoutSkillSepHyphen checkoutSkillSep = "-"

// checkoutSkillDir is a checkout's skill directory as the helper reads it:
// Dir, below the checkout's root, whose skills are the directories directly
// in it, written as a string; or, Recursive, every one a walk of it reaches,
// or a walk's options set, written as an object.
type checkoutSkillDir struct {
	Dir       string `json:"dir"`
	Recursive bool   `json:"recursive,omitempty"`
	checkoutWalk
}

// checkoutWalk is how the helper walks a skill directory past Pi's walk, as
// Grok Build 1.0 does: on below a skill (Through), dot directories and
// node_modules too (Every), to Depth directories below it, or its command
// files as skills (Commands).
type checkoutWalk struct {
	Through  bool `json:"through,omitempty"`
	Every    bool `json:"every,omitempty"`
	Depth    int  `json:"depth,omitempty"`
	Commands bool `json:"commands,omitempty"`
}

// MarshalJSON writes d in the helper's shape.
func (d checkoutSkillDir) MarshalJSON() ([]byte, error) {
	if !d.Recursive && d.checkoutWalk == (checkoutWalk{}) {
		return json.Marshal(d.Dir)
	}
	type wire checkoutSkillDir
	return json.Marshal(wire(d))
}

// checkoutSlot is one instruction slot as the helper reads it: Names, the
// file names of which it hands the first, written as a list; or Tree, a
// directory walked for its files, written as an object (internal/notehelper's
// "Checkouts in the workspace").
type checkoutSlot struct {
	Names []string
	Tree  *checkoutTree
	// Inside follows a name's link only within the checkout; Once hands no
	// file an earlier slot handed; SkipBlank passes over a name's file of
	// whitespace alone for the next name (Kimi Code, measured on 2.7.2).
	Inside    bool `json:"inside,omitempty"`
	Once      bool `json:"once,omitempty"`
	SkipBlank bool `json:"skipBlank,omitempty"`
}

// checkoutTree is a tree slot: the directory below a checkout's root, the
// suffix of a handed file's name, the harness whose walk and frontmatter
// reading the helper follows, and the frontmatter scope that leaves a file
// out, nil for none; Once, as [checkoutSlot]'s.
type checkoutTree struct {
	Tree   string         `json:"tree"`
	Suffix string         `json:"suffix"`
	Form   checkoutForm   `json:"form"`
	Scoped *checkoutScope `json:"scoped,omitempty"`
	Once   bool           `json:"once,omitempty"`
}

// checkoutForm is a harness whose tree walk the helper knows (its treeForm).
type checkoutForm string

const (
	// checkoutFormClaude is Claude Code's walk of .claude/rules.
	checkoutFormClaude checkoutForm = "claude"
	// checkoutFormCopilot is Copilot 1.0.129's walk of .claude/rules.
	checkoutFormCopilot checkoutForm = "copilot"
	// checkoutFormQwen is Qwen Code's walk of .qwen/rules.
	checkoutFormQwen checkoutForm = "qwen"
	// checkoutFormGrok is Grok Build's read of .grok/rules and .claude/rules
	// (flat, dot files too).
	checkoutFormGrok checkoutForm = "grok"
	// checkoutFormAgy is Antigravity CLI's read of .agents/rules (flat, dot
	// files too, always-on rules alone).
	checkoutFormAgy checkoutForm = "agy"
)

// checkoutScope is the frontmatter keys that scope a file to paths, the first
// present deciding, and the patterns that match every path.
type checkoutScope struct {
	Keys  []string `json:"keys"`
	Whole []string `json:"whole"`
}

// MarshalJSON writes s in the helper's shape: a tree as an object, names as a
// list.
func (s checkoutSlot) MarshalJSON() ([]byte, error) {
	switch {
	case s.Tree != nil:
		return json.Marshal(s.Tree)
	case s.Inside || s.Once || s.SkipBlank:
		return json.Marshal(struct {
			Names     []string `json:"names"`
			Inside    bool     `json:"inside,omitempty"`
			Once      bool     `json:"once,omitempty"`
			SkipBlank bool     `json:"skipBlank,omitempty"`
		}{s.Names, s.Inside, s.Once, s.SkipBlank})
	}
	return json.Marshal(s.Names)
}

// checkoutUnlimited is the [checkoutSpec.Limit] of a harness that bounds no
// instruction file it reads.
var checkoutUnlimited *int

// launchConfig is the helper's checkout-launch config: spec, h's places, the
// box's workspace, where every clone is ([sandbox.CloneRecipe]) wherever the
// harness starts, the repositories the run pushes to first, and the seats'
// namespace reserved, so no repository's skills are listed under it.
func (h checkoutHome) launchConfig(paths Paths, spec checkoutSpec, repos []string) []byte {
	config := map[string]any{"workdir": sandbox.Workspace(paths.Home), "state": h.state, "agents": h.sections, "first": repos,
		"instructions": spec.Instructions, "limit": spec.Limit, "firingLimit": spec.FiringLimit,
		"skillDirs": spec.SkillDirs, "skills": h.skills, "copied": h.copied, "staging": siblingStagings + h.box,
		"reserved":         append([]string{sandbox.SkillNamespace}, spec.Reserved...),
		"nestedSkillsOnly": spec.NestedSkillsOnly, "importInstructions": spec.ImportInstructions,
		"skillSep": spec.SkillSep}
	if h.shares() {
		// THE LOCK AND THE REMOVAL ARE THIS PACKAGE'S SHELL, which the run's end
		// and the clear run too, so the helper holds a copy by one protocol.
		config["share"] = map[string]string{"held": h.copied, "box": h.box, "lock": copyLockShell(),
			"gone": copyGoneShell()}
	}
	if spec.ListedAs != "" {
		config["listedAs"] = spec.ListedAs
	}
	if len(spec.HomeSkills) > 0 {
		config["homeSkills"] = spec.HomeSkills
	}
	if spec.Gated {
		config["gated"] = true
	}
	if spec.Budget != nil {
		config["budget"] = spec.Budget
	}
	if len(spec.Skipped) > 0 {
		config["skipped"] = spec.Skipped
	}
	if spec.RepoConfig != nil {
		config["repoConfig"] = spec.RepoConfig
	}
	launch, _ := json.Marshal(config)
	return launch // strings, lists, maps of strings, booleans and ints cannot fail to encode
}

// gate is the part of a run's script that hands the harness its checkouts'
// instructions and skills before it starts, and sets hk where the box holds
// the helper a nested hook runs: an earlier run's instructions put back
// ([putBackHome]) and the home's own held afresh ([holdHomeAt]: the person's
// own where another run holds it too), the copies an earlier run
// listed and the state with its staging removed, checkout-launch run, and the
// checkouts' sections written after the home's own (where the home has none,
// after the first fallback file there, [checkoutHome]) through a link as the
// home keeps the file, its directory made where there is none (a fresh home,
// or a Qwen Code context.fileName naming a path below it; [heldMade]), the
// file left untouched where they hand nothing or the harness reads none.
func (h checkoutHome) gate() string { return h.prepare() + h.compose() }

// prepare is [checkoutHome.gate] up to checkout-launch: the hold, the
// removals and the launch, which write the sections [checkoutHome.compose]
// puts in place.
func (h checkoutHome) prepare() string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	ra := ""
	if len(h.agents) == 1 {
		ra = q(h.agents[0])
	}
	line(`rr=%s; rh=%s; rk=%s; ra=%s; rha=%s; rw=%s; rq=%s; hk=`, q(h.state), q(h.helper), q(h.skills), ra,
		q(h.held), q(h.copied), q(h.sections))
	if h.holdsHome() {
		h.holdHome(line)
	}
	line(`%s || exit 1`, h.removeCopies())
	line(`%s`, h.removeSiblingStaging())
	line(`: > "$rw" && rm -rf "$rr" "$rq" && mkdir -p "$rr" || exit 1`)
	line(`if [ -f "$rh" ]; then`)
	line(`  chmod 700 "$rh" || exit 1`)
	launch := fmt.Sprintf(`"$rh" -adapter checkout-launch -config %s < %%s || { echo 'crewlet: the run could not hand its repositories their instructions' >&2; exit 1; }`,
		q(h.launch))
	if h.gateCmd == "" {
		line(`  %s`, fmt.Sprintf(launch, "/dev/null"))
	} else {
		line(`  %s`, h.gateCmd) // which writes the gate, an empty one where the harness cannot answer
		line(`  %s`, fmt.Sprintf(launch, q(h.gateFile())))
	}
	line(`  hk=1`)
	line(`else`)
	line(`  echo 'crewlet: this box has no note helper for its machine, so the run starts without the instructions and skills of its repositories, and without the hook that hands a checkout cloned during it its instructions and skills' >&2`)
	line(`fi`)
	return b.String()
}

// holdHome is the gate's shell putting an earlier run's instruction file back
// and holding the home's own afresh ([checkoutHome.gate]).
func (h checkoutHome) holdHome(line func(string, ...any)) {
	q := shellword.Quote
	line(`crkp=; %s || exit 1`, h.putBack())
	// ONE A RUN LEFT CHANGED AND CLOSED IS STILL HELD ([heldKeeps]), so it stays
	// the file of the home this run holds, whichever would be chosen now: the
	// copy held is that file's.
	if h.agentsFrom != "" {
		// NO CANDIDATE where the setting names no file: the harness reads no
		// home file, so none is held or written.
		line(`if [ -n "$crkp" ]; then ra=$rhl; else ra= rf=; while IFS= read -r rc; do [ -n "$rf" ] || rf=$rc; if [ -e "$rc" ]; then ra=$rc; break; fi; done < %s; [ -n "$ra" ] || ra=$rf; fi`,
			q(h.agentsFrom))
		line(`[ -z "$ra" ] || printf '%%s\n' "$ra" > "$rha%s" || exit 1`, heldLive)
	} else if len(h.agents) > 1 {
		// THE FILE THE HARNESS READS, named before it is held, so a run killed
		// past here is put back by the next ([checkoutHome.putBack]).
		words := make([]string, len(h.agents))
		for i, a := range h.agents {
			words[i] = q(a)
		}
		line(`if [ -n "$crkp" ]; then ra=$rhl; else for rc in %s; do if [ -e "$rc" ]; then ra=$rc; break; fi; done; [ -n "$ra" ] || ra=%s; fi`,
			strings.Join(words, " "), q(h.agents[0]))
		line(`printf '%%s\n' "$ra" > "$rha%s" || exit 1`, heldLive)
	}
	line(`[ -z "$ra" ] || %s || exit 1`, holdHomeAt(`"$ra"`, h.held, h.box))
	if h.fallback != "" {
		// THE TEXT THE HARNESS WOULD LOAD IN THE HOME FILE'S PLACE opens the
		// one the run makes, so the person keeps it ([checkoutHome]).
		line(`ro=%s; rm -f "$ro" && if [ -e "$rha" ]; then cp "$rha" "$ro"; elif [ -f %s ]; then while IFS= read -r rn; do `+
			`if [ -f "$rn" ]; then cp "$rn" "$ro" || exit 1; break; fi; done < %s; fi || exit 1`,
			q(h.homeText), q(h.fallback), q(h.fallback))
	}
}

// compose is the shell writing the home's instruction file from what
// [checkoutHome.prepare] held and the launch wrote: the run's own (where h has
// a file of them), the home's own, then the sections, through a link as the
// home keeps it, its directory made where there is none ([heldMade]); left
// untouched where the run adds nothing or the harness reads no home file. One
// closed to writes fails the run before its harness, naming the file and the
// way out. A Copilot run composes again for each launch attempt
// (copilotAttempts).
func (h checkoutHome) compose() string {
	if !h.holdsHome() {
		return ""
	}
	home := `"$rha"`
	if h.fallback != "" {
		home = `"$ro"`
	}
	has, text := `[ -s "$rq" ]`, `{ if [ -s `+home+` ]; then cat `+home+`; printf '\n\n'; fi; cat "$rq"; }`
	if h.own != "" {
		o := shellword.Quote(h.own)
		has = `{ [ -s "$rq" ] || [ -s ` + o + ` ]; }`
		text = `{ rs=; for rf in ` + o + ` ` + home + ` "$rq"; do if [ -s "$rf" ]; then printf "$rs"; cat "$rf"; rs='\n\n'; fi; done; }`
	}
	return fmt.Sprintf(`if %s && [ -n "$ra" ]; then %s > "$rq.all" && `+
		`{ rmd=$(dirname "$ra"); rmt=; while [ ! -e "$rmd" ]; do rmt=$rmd; rmd=$(dirname "$rmd"); done; rmw=; `+
		`if [ -e "$ra" ]; then [ -w "$ra" ] || rmw="it is read-only: make it writable (chmod u+w), or point a link at a writable copy"; `+
		`elif [ ! -w "$rmd" ]; then rmw="its directory $rmd cannot be written by the box's user: make the directory writable"; fi; `+
		`[ -z "$rmw" ] || { echo "crewlet: the run was not started: its instructions could not be added to the box home's $ra: $rmw" >&2; exit 1; }; `+
		`[ -z "$rmt" ] || { printf '%%s\n' "$rmt" > "$rha%s" && mkdir -p "$(dirname "$ra")"; }; } && `+
		`cat "$rq.all" > "$ra" && rm -f "$rq.all" || exit 1; fi`+"\n", has, text, heldMade)
}

// restore is the shell marking the run ended once no firing holds the
// state's lock, so a firing that began claims and copies all it will before
// the copies are removed, and one after claims nothing (internal/notehelper's
// endedMarker; [checkoutEndedWait]), putting the home's
// own instruction file back once the harness has stopped ([putBackHome]), and
// removing the run's copies ([checkoutHome.removeCopies]) and what a firing
// left in staging ([checkoutHome.staging], [checkoutHome.removeSiblingStaging]),
// so no repository's skill stays in the home's skills past its run, each step
// whatever came of the others ([everyStep]). A second run of it changes
// nothing; the next run's gate, or the clear before it, repairs a run killed
// before it ran.
func (h checkoutHome) restore() string {
	q := shellword.Quote
	// A state a run left closed is opened, and a lock it left no file (a fifo
	// would hold flock's open) is never taken; an ended it left a directory
	// still says the run ended.
	ended := fmt.Sprintf(`[ ! -d %[1]s ] || [ -L %[1]s ] || { chmod u+rwx -- %[1]s 2> /dev/null; `+
		`{ [ ! -e %[1]s/lock ] || { [ -f %[1]s/lock ] && [ ! -L %[1]s/lock ]; }; } && `+
		`flock -w %[2]d %[1]s/lock touch %[1]s/ended 2> /dev/null || : > %[1]s/ended || [ -e %[1]s/ended ]; }`,
		q(h.state), checkoutEndedWait)
	return everyStep(ended, h.putBack(), h.removeCopies(), removeAny(q(h.staging())),
		h.removeSiblingStaging())
}

// shares reports whether the skills directory is the home's, which other
// boxes' homes may lead to as well, so its copies are held ([releaseCopies])
// rather than listed.
func (h checkoutHome) shares() bool { return h.skills != "" && !h.skillsOwn }

// removeCopies is the shell giving up the run's copies in a directory of the
// home's ([releaseCopies]); of one of the run's own it removes every copy the
// run listed in copied, a line naming no single entry (empty, holding a
// slash, `.` or `..`) refused, and then the list.
func (h checkoutHome) removeCopies() string {
	q := shellword.Quote
	if h.shares() {
		return releaseCopies(h.skills, h.copied, h.box)
	}
	if h.skills == "" { // a home its harness's roots load their skills in place of: nothing is copied
		return removeAny(q(h.copied))
	}
	return fmt.Sprintf(`{ if %[3]s; then %[4]s; else { if [ -f %[1]s ]; then while IFS= read -r rl; do case "$rl" in ""|*/*|.|..) ;; *) rm -rf %[2]s/"$rl";; `+
		`esac; done < %[1]s; fi && rm -f %[1]s; }; fi; }`, q(h.copied), q(h.skills), lostFile(q(h.copied)),
		homeLost(q(h.copied), sandbox.HomeLeftSkills, q(h.skills)))
}

// checkoutEndedWait is the most seconds restore waits for a firing to let go
// of the state's lock before it marks the run ended all the same: a firing's
// own bound (codexNestedTimeout, piNestedTimeout), past which its harness has
// given up on it. A box without flock(1) marks it at once, as before.
const checkoutEndedWait = codexNestedTimeout

// ended is the shell a run's script puts its home back with once its harness
// has stopped, however it exits: restore, the harness's own
// ([homeKeeper]), then what the firings left out
// ([checkoutHome.saySkipped]), LAST, since the restore waits for a firing still
// running ([checkoutHome.restore]), whose line would otherwise be written after
// the log was printed and never read. Each step whatever came of the other
// ([everyStep]). A log no script printed, a killed run's, goes with the
// checkout state at the next launch's clear ([Runner.launchClears]).
func (h checkoutHome) ended(restore string) string { return everyStep(restore, h.saySkipped()) }

// saySkipped is the shell printing what the run's nested hook left out
// (internal/notehelper's skippedLog), and what still waited for it (sayWaits), to
// the run's error stream once the harness has stopped, and removing it, so a second run of it, or of the
// script's end, says no line twice: no harness shows a hook's stderr in the
// run's output (measured: Codex 0.171.0, and 0.172.0, keep it nowhere; Claude
// Code 2.1.330 only in its session transcript).
func (h checkoutHome) saySkipped() string {
	return h.sayWaits + fmt.Sprintf(`if [ -f %[1]s ] && [ ! -L %[1]s ] && [ -s %[1]s ]; then cat %[1]s >&2; rm -f %[1]s; fi`,
		shellword.Quote(h.skipped()))
}

// skipped is the run's skip log (internal/notehelper's skippedLog), which
// [checkoutHome.saySkipped] prints once the harness has stopped.
func (h checkoutHome) skipped() string { return h.state + "/skipped" }

// putBack is the shell putting the home's own instruction file back
// ([putBackHome]): of several candidates, the one the run held, named at
// held+[heldLive], which goes last, so it runs any number of times, and stays
// while the person's own is still held ([heldKeeps]). One
// candidate is the only file the run can hold, so nothing names it.
func (h checkoutHome) putBack() string {
	if !h.holdsHome() {
		return ":"
	}
	if len(h.agents) == 1 {
		live := shellword.Quote(h.agents[0])
		return "{ " + putBackHomeAt(live, h.held, h.box, sandbox.HomeLeftInstructions) + ` && { [ -n "$crkp" ] || { ` +
			h.removeMade(live) + "; }; }; }"
	}
	q := shellword.Quote
	at := q(h.held + heldLive)
	// WHICH CANDIDATE WAS HELD, LOST, or naming no candidate, leaves the held
	// copy nowhere to go: never written over a file the harness does not read.
	// The made record goes with it, as no later live may be judged by it.
	lost := homeLost(strings.Join([]string{at, q(h.held), q(h.held + heldNone), q(h.held + heldLink),
		q(h.held + heldMade), q(h.held + heldTarget), q(h.held + heldToken)}, " "),
		sandbox.HomeLeftInstructions, at)
	return fmt.Sprintf(`{ if %[4]s; then %[5]s; elif [ -f %[1]s ]; then rhl=$(cat %[1]s) && if %[6]s; then %[2]s && { [ -n "$crkp" ] || { %[3]s && rm -f %[1]s; }; }; `+
		`else %[5]s; fi; fi; }`, at, putBackHomeAt(`"$rhl"`, h.held, h.box, sandbox.HomeLeftInstructions), h.removeMade(`"$rhl"`),
		lostFile(at), lost, h.candidate(`"$rhl"`))
}

// candidate is the shell test for the shell word live naming one of the home
// files the harness reads: one of h.agents, or a line of agentsFrom where that
// is a file of the run's own.
func (h checkoutHome) candidate(live string) string {
	q := shellword.Quote
	if h.agentsFrom != "" {
		from := q(h.agentsFrom)
		return `{ [ -f ` + from + ` ] && [ ! -L ` + from + ` ] && grep -Fxq -- ` + live + ` ` + from + `; }`
	}
	words := make([]string, len(h.agents))
	for i, a := range h.agents {
		words[i] = q(a)
	}
	return `{ case ` + live + ` in ` + strings.Join(words, "|") + `) true;; *) false;; esac; }`
}

// removeMade is the shell removing, once the home file at the shell word live
// is put back, each directory the gate made for it ([heldMade]), deepest
// first, while it is empty, up to the one recorded; one the home had, or a
// record naming no directory above live, is left alone.
func (h checkoutHome) removeMade(live string) string {
	m := shellword.Quote(h.held + heldMade)
	return fmt.Sprintf(`if %[3]s; then %[4]s; elif [ -f %[1]s ]; then rmt=$(cat %[1]s) && rmd=$(dirname %[2]s) && case $rmd in "$rmt"|"$rmt"/*) `+
		`while rmdir "$rmd" 2> /dev/null && [ "$rmd" != "$rmt" ]; do rmd=$(dirname "$rmd"); done;; esac; rm -f %[1]s; fi`, m, live,
		lostFile(m), removeAny(m))
}
