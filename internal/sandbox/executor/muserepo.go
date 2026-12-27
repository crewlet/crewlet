package executor

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// museRulesNames is the rules file Muse Code 1.4.25 loads from a directory a
// session starts in: the first of these that exists, by exact name, the
// others named on its error stream as ignored (measured).
var museRulesNames = []string{"AGENTS.md", "CLAUDE.md", ".agents/AGENTS.md", ".claude/CLAUDE.md"}

// museCheckouts is what a Muse Code 1.4.25 session started at a repository's
// root reads of it (measured): one rules file ([museRulesNames]) and the
// skills of its .agents/skills, .claude/skills and .codex/skills, .agents'
// winning a name; all of a checkout's whole, within the rules reminder's bound
// it shares with the home's file; never its hooks, MCP servers, settings, agents
// or commands. A copy is left out where Muse would not list it beside a skill of
// its name (rows so1-so6, fn1-fn4): in ~/.config/muse/skills, the start
// directory's, ~/.agents/skills and, where foreignSkills says Muse lists them,
// ~/.claude/skills and ~/.codex/skills. started says the sections go into the
// start directory's own file, which alone the reminder's bound holds;
// foreignRules that Muse loads another harness's in the home file's absence.
func museCheckouts(paths Paths, started, foreignRules, foreignSkills bool) checkoutSpec {
	work := paths.Home + "/" + sandbox.WorkspaceSubdir
	spec := checkoutSpec{Instructions: []checkoutSlot{{Names: museRulesNames}}, Limit: checkoutUnlimited,
		SkillDirs: []checkoutSkillDir{{Dir: ".agents/skills"}, {Dir: ".claude/skills"}, {Dir: ".codex/skills"}}}
	if started {
		own := []string{paths.MuseConfig() + "/AGENTS.md", paths.MuseConfig() + "/CLAUDE.md"}
		if foreignRules {
			own = append(own, museForeignRules(paths)...)
		}
		spec.Budget = &checkoutBudget{Form: museBudget, Own: own}
	}
	dirs := []string{paths.MuseConfig() + "/skills", work + "/.agents/skills", work + "/.claude/skills",
		work + "/.codex/skills"}
	if foreignSkills {
		dirs = append(dirs, paths.Home+"/.claude/skills", paths.Home+"/.codex/skills")
	}
	for _, dir := range dirs { // the skill directories directly in each, dot ones too, as ~/.agents/skills
		spec.HomeSkills = append(spec.HomeSkills, checkoutSkillDir{Dir: dir, Recursive: true,
			checkoutWalk: checkoutWalk{Every: true, Depth: 1}})
	}
	spec.ListedAs, spec.Reserved = museListedAs, museReserved
	return spec
}

// museReserved is the tags no checkout takes on a Muse Code run: 1.4.25
// refuses a skill named `bundled:...` or `plugin:...` at load, saying so only on
// its error stream (measured, rows p2 and p5), so a checkout named either
// would lose every copy unseen; it is tagged `bundled-2`, `plugin-2` instead.
var museReserved = []string{"bundled", "plugin"}

// museListedAs is the note helper's listing rule for Muse Code 1.4.25: a
// home skill listed under its frontmatter's name, else its directory's.
const museListedAs = "muse"

// museBudget is the note helper's budget form for Muse Code 1.4.25's rules
// reminder (internal/notehelper's checkoutmuse.go).
const museBudget = "muse"

// checkoutHome is where a Muse Code run keeps its checkouts' instructions
// and skills ([checkoutHome]): an AGENTS.md of the run's own in its start
// directory ([startRules]), Muse reading instructions from there and the home
// alone (measured on 1.5.5: no flag, setting or variable names another file);
// and ~/.agents/skills, each copied as `<repository>:<skill>`.
func (Muse) checkoutHome(paths Paths) checkoutHome {
	return checkoutHome{box: paths.Box, state: paths.MuseCheckouts(), helper: paths.MuseNoteHelper(), launch: paths.MuseCheckoutLaunch(),
		sections: paths.MuseCheckoutSections(), skills: paths.MuseSkills(), copied: paths.MuseCheckoutCopied(),
		start: &startRules{dir: sandbox.Workspace(paths.Home), reads: museRulesNames, asked: paths.MuseStartAsked(),
			name: museRulesNames[0], sum: paths.MuseStartSum(), box: paths.Box}}
}

var _ homeKeeper = Muse{}

// homeRestore puts the home's own settings back over the run's
// ([musePutBack]), removing the checkouts' copies and the run's file in its
// start directory ([checkoutHome.restore]), and gives up the run's own skills
// ([releaseRunSkills]), each whatever came of the others
// ([everyStep]), run by the script as it exits and by the clear before every
// run, whichever harness it runs.
func (m Muse) homeRestore(p Paths) string {
	return everyStep(musePutBack(p), m.checkoutHome(p).restore(),
		releaseRunSkills(p.MuseSkills(), p.MuseSkillHeld, p))
}

// museForeignRules is the foreign personal rules files Muse Code 1.4.25
// loads, the first that exists, where neither of the home's own does and
// `context.foreign_personal_rules` is not false (measured, rows hf7-hf10,
// fr4-fr7): ~/.claude/CLAUDE.md, then ~/.codex/AGENTS.md.
func museForeignRules(paths Paths) []string {
	return []string{paths.Home + "/.claude/CLAUDE.md", paths.Home + "/.codex/AGENTS.md"}
}

// museForeignOn is whether the home's settings leave Muse loading another
// harness's personal rules and skills: `context.foreign_personal_rules` and
// `foreign_personal_skills`, each on unless false (measured, rows fr4-fr7 and
// swforeign). Settings Muse cannot read refuse the run at its start.
func museForeignOn(settings []byte) (rules, skills bool) {
	var held struct {
		Context struct {
			Rules  json.RawMessage `json:"foreign_personal_rules"`
			Skills json.RawMessage `json:"foreign_personal_skills"`
		} `json:"context"`
	}
	_ = json.Unmarshal(settings, &held)
	return string(held.Context.Rules) != "false", string(held.Context.Skills) != "false"
}

// museNestedHookID is the id of the run's nested hook in its plugin
// ([musePluginManifest]).
const museNestedHookID = "posttooluse-checkouts"

// museNestedCommand is the nested hook's command: the run's note helper as the
// one-shot `muse-nested` adapter, reading the state checkout-launch wrote.
func museNestedCommand(paths Paths) []string {
	return []string{paths.MuseNoteHelper(), "-adapter", "muse-nested", "-config", paths.MuseCheckouts() + "/nested.json"}
}

// MuseCheckouts is the run's checkout state ([Muse.checkoutHome]): the
// checkouts handed, the lock and the nested hook's config, remade by every run.
func (p Paths) MuseCheckouts() string { return p.WorkDir() + "/muse-checkouts" }

// MuseCheckoutLaunch is the run's checkout-launch config ([museCheckouts]).
func (p Paths) MuseCheckoutLaunch() string { return p.WorkDir() + "/muse-checkout-launch.json" }

// MuseCheckoutSections is where checkout-launch writes the run's checkouts'
// instructions ([Muse.checkoutHome]).
func (p Paths) MuseCheckoutSections() string { return p.WorkDir() + "/muse-checkout-sections.md" }

// MuseCheckoutCopied lists, a name a line, the checkouts' skills a run copied
// into [Paths.MuseSkills], so the next run's gate, or the clear, removes them.
func (p Paths) MuseCheckoutCopied() string { return p.WorkDir() + "/muse-checkout-copied" }

// MuseStartAsked is what the launch found in the start directory
// ([startRules.look]).
func (p Paths) MuseStartAsked() string { return p.WorkDir() + "/muse-start-rules" }

// MuseStartSum is the digest of the rules file the run wrote in its start
// directory ([startRules.write]).
func (p Paths) MuseStartSum() string { return p.WorkDir() + "/muse-start-rules-sum" }
