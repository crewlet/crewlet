package executor

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotCheckouts is what a Copilot 1.0.129 session started in a checkout
// loads from its root at launch beside .github/instructions, which the run
// names in COPILOT_CUSTOM_INSTRUCTIONS_DIRS ([copilotInstructionDirs]):
// .github/copilot-instructions.md, AGENTS.md, CLAUDE.md, .claude/CLAUDE.md and
// GEMINI.md, each whole, then .claude/rules' unscoped files (measured, row c1;
// scope as Copilot's line reader reads it, row F1), with no bound of its own
// (Copilot never cuts; it refuses a launch past its static budget, which the
// run's relaunch answers); and the skills of .github/skills, .agents/skills,
// .claude/skills and .copilot/skills, the first holding a name winning it
// (row c1). Its nested firings hand skills alone: Copilot loads a cloned
// checkout's instructions itself. The checkout the run starts in is read by
// Copilot itself, and handed only what it leaves out (rc, [copilotRepoConfig]).
func copilotCheckouts(rc *checkoutRepoConfig) checkoutSpec {
	return checkoutSpec{RepoConfig: rc, Instructions: []checkoutSlot{{Names: []string{".github/copilot-instructions.md"}},
		{Names: []string{"AGENTS.md"}}, {Names: []string{"CLAUDE.md"}}, {Names: []string{".claude/CLAUDE.md"}},
		{Names: []string{"GEMINI.md"}},
		{Tree: &checkoutTree{Tree: ".claude/rules", Suffix: ".md", Form: checkoutFormCopilot, Scoped: &checkoutScope{
			Keys: []string{"applyTo", "paths"}, Whole: []string{"**", "**/*", "*"}}}}},
		Limit: checkoutUnlimited,
		SkillDirs: []checkoutSkillDir{{Dir: ".github/skills"}, {Dir: ".agents/skills"}, {Dir: ".claude/skills"},
			{Dir: ".copilot/skills"}},
		NestedSkillsOnly: true}
}

// copilotRepoListMax is the most bytes the run is told of checkouts whose
// config did not load: some thirty lines, a hundredth of the context Copilot
// refuses a launch past.
const copilotRepoListMax = 4 << 10

// copilotRepoConfig is the launch's repoConfig. A RUN STARTS IN ITS FIRST
// CHECKOUT WHATEVER ITS TRUST, as a person's session does: Copilot loads that
// one's instructions, skills and agents, and its own config
// ([repoconfig.Roots]) only where the seat trusts it, which the helper writes
// in the folders Copilot trusts as each run starts (ADR-0215, [copilottrust.Kept]).
func copilotRepoConfig(req sandbox.RunRequest, paths Paths) *checkoutRepoConfig {
	rc := &checkoutRepoConfig{Harness: repoconfig.Copilot, RuleMax: copilotRepoListMax,
		Trusts: &checkoutRepoTrusts{File: paths.CopilotConfig(), Person: req.Placement == sandbox.Direct}}
	return rc.read(req.RepoConfig)
}

// copilotRepoConfigInstruction is what a run is told of its checkouts' own
// config (ADR-0215).
func copilotRepoConfigInstruction(paths Paths) string {
	return repoConfigInstruction(repoconfig.Copilot, paths.CopilotNoteHelper(), "hooks, `.mcp.json` "+
		"servers, settings and `.copilot/skills`", "it loads of the checkout you start in alone, the first, and until then that one's "+
		"instructions, skills and agents still load. The start of your repositories' instructions lists each "+
		"checkout whose config did not load at this start, and why")
}

// copilotConfigAstray refuses a config.json kept through a link that leads to
// no file, before anything is written: every start sets the folders in it, and
// writing them would put a file in the link's place.
func copilotConfigAstray(ctx context.Context, box sandbox.Sandbox, file string) error {
	q := shellword.Quote(file)
	res, err := box.Exec(ctx, "if [ -L "+q+" ] && [ ! -e "+q+" ]; then echo astray; fi", sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: looking at %s: %w", file, err)
	}
	if strings.TrimSpace(res.Stdout) == "astray" {
		return fmt.Errorf("executor: %s is kept through a link that leads to no file: make the file it names, "+
			"or remove the link, and launch again", file)
	}
	return nil
}

// copilotExtensionsSwitch is the variable prompt mode needs to load the start
// directory's extensions; the run's script sets it where copilot-launch left
// its mark ([copilotStartIn]).
const copilotExtensionsSwitch = "GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS"

// copilotStartIn is the shell entering the directory one launch attempt starts
// in: the checkout copilot-launch names, or the run's own working directory
// (wd), as every attempt's launch is composed from there.
func copilotStartIn(state string) string {
	q := shellword.Quote
	return fmt.Sprintf(`cs=; [ ! -s %s ] || cs=$(cat %[1]s); cd "${cs:-$wd}" || { echo 'crewlet: the run could not enter the repository it starts in' >&2; exit 1; }`+"\n"+
		`if [ -f %s ]; then %s=true; export %[3]s; else unset %[3]s; fi`+"\n", q(state+"/start"), q(state+"/trusted"),
		copilotExtensionsSwitch)
}

// checkoutHome is where a Copilot run keeps its checkouts'
// instructions and skills ([checkoutHome]): the home's copilot-instructions.md,
// the run's standing instructions first and the home's own held beside the
// run, and the home's skills, which Copilot lists at launch, each copy named
// `<repository>:<skill>` within the 64 characters past which 1.0.129 drops a
// skill without a word (measured, row k2).
func (Copilot) checkoutHome(paths Paths) checkoutHome {
	return checkoutHome{box: paths.Box, state: paths.CopilotRepo(), helper: paths.CopilotNoteHelper(),
		launch: paths.CopilotCheckoutLaunch(), agents: []string{paths.CopilotInstructions()},
		held: paths.CopilotHeldInstructions(), sections: paths.CopilotRepoInstructions(),
		skills: paths.CopilotSkills(), copied: paths.CopilotRepoSkills(), own: paths.CopilotRunInstructions()}
}

// copilotInstructionDirs is the shell setting COPILOT_CUSTOM_INSTRUCTIONS_DIRS
// for one launch attempt: the person's own value as the script found it
// (pi, and ps whether it was set), with the attempt's directories (the
// launch's dirs file) appended after a `,`, which keeps the person's
// directories loading beside them (measured, row Nd). Never `=<checkout>`,
// which loads stray `*.instructions.md` from anywhere below it (row N7).
func copilotInstructionDirs(state string) string {
	return fmt.Sprintf(`cd=; [ ! -f %s ] || cd=$(cat %[1]s); if [ -n "$cd" ]; then COPILOT_CUSTOM_INSTRUCTIONS_DIRS=${pi:+$pi,}$cd; `+
		`export COPILOT_CUSTOM_INSTRUCTIONS_DIRS; elif [ -n "$ps" ]; then COPILOT_CUSTOM_INSTRUCTIONS_DIRS=$pi; `+
		`export COPILOT_CUSTOM_INSTRUCTIONS_DIRS; else unset COPILOT_CUSTOM_INSTRUCTIONS_DIRS; fi`,
		shellword.Quote(state+"/dirs"))
}

// copilotLaunchCompose is the shell composing one launch attempt's
// instructions: copilot-launch keeping args' sets where the box holds the
// helper (hk), n the sets there are, then the home file and the instruction
// directories.
func copilotLaunchCompose(paths Paths, args string) string {
	h := Copilot{}.checkoutHome(paths)
	q := shellword.Quote
	var b strings.Builder
	fmt.Fprintf(&b, `cd "$wd" || exit 1`+"\n"+`if [ -n "$hk" ]; then n=$(%s -adapter copilot-launch -config %s %s < /dev/null) || `+
		`{ echo 'crewlet: the run could not compose its repositories'"'"' instructions' >&2; exit 1; }; %s || n=0; fi`+"\n",
		q(h.helper), q(h.launch), args, countHeld("n"))
	b.WriteString(h.compose())
	b.WriteString(copilotInstructionDirs(h.state) + "\n")
	b.WriteString(copilotStartIn(h.state))
	return b.String()
}

// copilotStoreCheck is copilot_storecheck.mjs, which a run's script runs on
// the box's node after a refused launch attempt ([copilotAttempts]).
//
//go:embed copilot_storecheck.mjs
var copilotStoreCheck string

// copilotExtensionOff is the line a run says once, through its skip log
// ([checkoutHome.saySkipped]), where its home or the machine's policy switches
// the extension off (off, as the guard names each) and the run needs it for
// its checkouts alone: that never refuses the run (as a person's own session
// loads no extension either), so a checkout cloned during it is not handed,
// and a launch Copilot refuses for its static budget fails rather than start
// again onto an attempt nothing deleted ([copilotAttempts]).
func copilotExtensionOff(off []string) string {
	return "crewlet: a repository cloned during the run is not handed, and a launch Copilot refuses for its static " +
		"budget is not started again, since the run's extension is switched off: " + strings.Join(off, "; ") + "\n"
}

// copilotKeptSets is the file in a Copilot session's directory naming the
// checkouts whose launch sets its accepted launch kept, a name a line, packed
// with the session ([copilotPack]), written by the extension as the new
// session starts (copilot_steer.js), so a pack taken while it runs holds it: a
// resume launches with exactly them, never searching again ([copilotAttempts]).
// Copilot 1.0.129 resumes a session holding it and leaves it there (measured).
const copilotKeptSets = "crewlet-checkouts"

// The stream lines a Copilot run's script prints of its launch attempts
// ([copilotAttempts]): a relaunch, after which the stream is the next
// attempt's, and a run it ended for a cause the stream does not name.
const (
	copilotRelaunchMark = "crewlet.relaunch"
	copilotRefusedMark  = "crewlet.refused"
)

// copilotUnheldEvent is the line a run's script prints where Copilot holds
// nothing of the session it was to continue: the extension refused the run's one
// prompt (copilot_steer.js), so no turn of it began, whatever Copilot's stream
// opened with ([turnWatch]). copilotNothingHeld is what the run then says.
const (
	copilotUnheldEvent = "crewlet.resume_unheld"
	copilotNothingHeld = "crewlet: Copilot holds no message of the session this run continues: "
)

// copilotStaticBlocked is the warningType of Copilot 1.0.129's refusal of a
// launch, or of a request, whose static context passes the model's budget
// (measured, section 13).
const copilotStaticBlocked = "compaction_static_context_blocked"

// copilotAttempts is the part of a Copilot run's script that launches harness,
// with every handed checkout's launch set first, and again without the last
// set kept each time Copilot refuses a NEW session before any request for its
// static budget, which no run can know before launch (a hosted model's limits
// come from a catalogue at run time): at most one attempt more than the
// checkouts with a set, each refused one costing about 2 s on the pinned
// 1.0.129 (measured). Before a relaunch the refused attempt must be gone, its
// directory and its store rows (copilot_storecheck.mjs, on the box's node,
// which must load node:sqlite), else the run fails naming what was found. A
// resume launches with the sets its session stored, and is relaunched only out
// of the checkout it started in ([copilotStartLeft]); a run past its first
// answered request never is.
func copilotAttempts(paths Paths, harness string, mirrors map[string]string) string {
	q := shellword.Quote
	res := q(paths.Result())
	sessions := q(paths.CopilotHome() + "/" + copilotSessionState)
	refused := func(reason string) string {
		return `printf '%s\n' '{"type":"` + copilotRefusedMark + `","data":{"reason":"` + reason + `"}}'`
	}
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`[ ! -s %s ] || [ ! -d "$rr" ] || cat %[1]s >> "$rr/skipped"`, q(paths.CopilotExtensionOff()))
	// THE SETS KEPT (ka): a count (kv, -1 for all) or, on a resume, the file
	// naming them, kept apart so the count holds only numbers.
	line(`ks=%s/"$s"/%s; kf=-keep kv=-1 ka=-1 n=0 at=0 wd=$PWD`, sessions, copilotKeptSets)
	line(`[ "$k" = no ] || { kf=-kept; ka=$ks; }`)
	// WHAT THIS ATTEMPT WROTE, past the so bytes the result held at its launch:
	// from the last of them, which the second tail drops, so the shell adds
	// nothing to a size (mksh's integers wrap at 2³¹).
	line(`fresh() { if [ "$so" = 0 ]; then cat %[1]s; else tail -c +"$so" %[1]s | tail -c +2; fi 2> /dev/null; }`, res)
	line(`refused() { fresh | grep -qF '"warningType":"%[1]s"' && ! fresh | grep -qF '"type":"assistant.message"'; }`,
		copilotStaticBlocked)
	// THE STORE CHECK'S NODE, asked only once a relaunch is due: node:sqlite
	// loads without a flag from Node 22.13 and 23.4, and Copilot names no floor
	// (a standalone Copilot needs no node at all), so a launch that fits needs none.
	line(`sqlite() { node -e 'require("node:sqlite")' > /dev/null 2>&1 && return 0; `+
		`nv=$(node --version 2> /dev/null) || nv=; case $nv in v[0-9]*) case $nv in *[!v0-9.]*) nv=unreadable;; esac;; *) nv=none;; esac; `+
		`printf '{"type":"%s","data":{"reason":"node","node":"%%s"}}\n' "$nv"; return 1; }`, copilotRefusedMark)
	line(`cleared() { if [ -e %s/"$s" ]; then printf '{"type":"%s","data":{"reason":"state","session":"%%s"}}\n' "$s"; return 1; fi; `+
		`node %s %s "$s"; }`, sessions, copilotRefusedMark, q(paths.CopilotStoreCheck()),
		q(paths.CopilotHome()+"/session-store.db"))
	b.WriteString(copilotStartLeft(paths))
	if len(mirrors) > 0 {
		b.WriteString(copilotMap(paths, mirrors))
		harness = copilotMappedEnv + harness + copilotMappedFlag
	}
	line(`while :; do`)
	line(`at=$((at + 1))`)
	b.WriteString(copilotLaunchCompose(paths, `"$kf" "$ka"`))
	if len(mirrors) > 0 {
		line(`mapped`)
	}
	line(`printf '%%s\n' "$at" > %s && rm -f %s || exit 1`, q(paths.CopilotAttempt()), q(paths.CopilotArmed()))
	line(`[ "$at" = 1 ] || exec < "$bf"`)
	line(`so=$(wc -c < %s 2> /dev/null | tr -d ' '); case $so in ''|*[!0-9]*) so=0;; esac`, res)
	watch, unwatch := overWatch(paths, copilotOver(paths), overInterrupt)
	b.WriteString(launchWatched(harness, watch, paths))
	b.WriteString(unwatch)
	line(`[ -z "$over" ] || printf '%%s\n' '{"type":"%s"}'`, copilotOverEvent)
	if len(mirrors) > 0 {
		b.WriteString(copilotMapSeen(paths))
	}
	line(`{ [ -z "$endedas" ] && [ "$code" != 0 ] && refused; } || break`)
	line(`if [ "$k" = yes ]; then if startleft; then printf '{"type":"%s","data":{"resumed":true}}\n'; continue; fi; %s; break; fi`,
		copilotRelaunchMark, refused("resume"))
	line(`left=$n; [ "$kv" = -1 ] || left=$kv`)
	line(`if [ "$left" -le 0 ]; then %s; break; fi`, refused("alone"))
	// NO RELAUNCH WITHOUT THE EXTENSION'S DELETE: switched off as the guard saw
	// it, or not run at all, as its missing mark says (it writes one as the
	// session starts, before Copilot refuses it).
	line(`if [ -f %s ] || [ ! -f %s ]; then %s; break; fi`, q(paths.CopilotExtensionOff()), q(paths.CopilotArmed()),
		refused("extension"))
	line(`sqlite || break`)
	line(`cleared || break`)
	line(`kv=$((left - 1)); ka=$kv`)
	line(`printf '{"type":"%s","data":{"kept":%%d,"sets":%%d}}\n' "$kv" "$n"`, copilotRelaunchMark)
	line(`done`)
	if len(mirrors) > 0 {
		line(`rm -rf %s %s`, q(paths.CopilotMirror()), q(paths.CopilotMapSeen()))
	}
	// A CHECKOUT EXTENSION THAT NEVER RAN, said once: written, not switched off
	// as the guard saw it, its session's mark missing, and that session begun
	// in this run, its journal grown past what it held at launch (el lines,
	// en rotations): a Copilot that exits before its session starts (a failed
	// sign-in, an unknown model) ran no extension through no setting's doing.
	line(`if [ -n "$hk" ] && [ -d "$rr" ] && [ ! -f %s ] && [ -f %s ] && [ "$endedas" != before ] && [ ! -f %s ] && `+
		`[ -s "$ev" ] && { { ec=$(wc -l < "$ev" | tr -d ' ') && %s; } || { %s; [ "$rx" -gt "$en" ]; }; }; then `+
		`printf '%%s\n' %s >> "$rr/skipped"; fi`, q(paths.CopilotExtensionOff()), q(paths.CopilotExtension()+"/extension.mjs"),
		q(paths.CopilotArmed()), sizeBelow("el", "ec"), copilotLastRotated("rx"), q(copilotExtensionNotRun))
	return b.String()
}

// copilotStartLeft is the shell function startleft: a resume Copilot refused
// in the checkout it starts in (cs) for its static budget, one cloned or grown
// since the session was kept, leaves it for the working directory, so what a
// checkout holds never ends a session it could go on without. It names that
// checkout not started in in the session's kept names ([copilotKeptSets]), as
// a new session's relaunch does, so no later resume tries it again; it fails
// where the run started in none. The
// refused resume left only its brief in the journal, which the next resumes
// (measured on 1.0.129), so nothing is deleted.
func copilotStartLeft(paths Paths) string {
	return fmt.Sprintf(`startleft() { [ -n "$cs" ] && grep -qxF -e "${cs##*/}" %s || return 1; `+
		`{ [ ! -f "$ks" ] || grep -vxF -e "${cs##*/}" "$ks"; printf '/%%s\n' "${cs##*/}"; } > "$ks.new" && mv -f "$ks.new" "$ks"; }`+"\n",
		shellword.Quote(Copilot{}.checkoutHome(paths).state+"/sets"))
}

// copilotExtensionNotRun is the line a run says once where the extension it
// wrote to hand its checkouts never ran: Copilot loaded no extension, which
// the guard did not see (it asks Copilot only for a run with Crewlet's
// servers, notes or a cap).
const copilotExtensionNotRun = "crewlet: a repository cloned during the run was not handed, since the run's " +
	"extension did not run: Copilot loads none where the home's settings set extensions.mode to \"disabled\" or " +
	"list user:crewlet-notes in extensions.disabledExtensions, or a policy's strictPluginOnlyCustomization locks " +
	"extensions; Copilot's own log names an extension it failed to load"
