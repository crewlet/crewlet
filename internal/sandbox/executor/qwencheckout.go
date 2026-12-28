package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenCheckouts is what Qwen Code 0.28.4 loads from a repository's root
// started there and never from a checkout below where it starts, not even on
// a read (measured, B2b): its context files, QWEN.md and AGENTS.md unless
// context.fileName names others (the script's helper sets them,
// [qwenCheckoutsGate]), then the always-on rules of .qwen/rules, each as it
// loads one (its body, no bound measured; the helper's qwen form), and the
// skills of .qwen/skills and .agents/skills (.qwen winning a name, no recursion), copied
// as `<repository>-<skill>` beside the run's own `crewlet-<skill>`. Qwen Code
// imports no file from outside the directory a context file is in, so
// the text is copied; a checkout's own relative imports are not followed.
var qwenCheckouts = checkoutSpec{Instructions: []checkoutSlot{{Names: []string{"QWEN.md"}},
	{Names: []string{"AGENTS.md"}}, {Tree: &checkoutTree{Tree: ".qwen/rules", Suffix: ".md", Form: checkoutFormQwen,
		Scoped: &checkoutScope{Keys: []string{"paths"}}}}},
	Limit: checkoutUnlimited, FiringLimit: &qwenFiringLimit,
	SkillDirs: []checkoutSkillDir{{Dir: ".qwen/skills"}, {Dir: ".agents/skills"}}, SkillSep: checkoutSkillSepHyphen}

// qwenFiringLimit bounds the files one qwen-nested firing hands, each counted
// with its frame: the most measured to reach Qwen Code 0.28.4's next request
// whole through a hook's additionalContext is 300,000 bytes (B2b's hookbig
// row), and 192 KiB of framed files beside the listings' 64 KiB stays under
// it. A file past what is left is named in the skip listing, to be read.
var qwenFiringLimit = 192 << 10

// checkoutHome is where a Qwen Code run keeps its checkouts' instructions
// and skills ([checkoutHome]): a directory of the run's own
// ([Paths.QwenInstructions]), so no context file of the home's is written, and
// ~/.qwen/skills.
func (QwenCode) checkoutHome(paths Paths) checkoutHome {
	return checkoutHome{box: paths.Box, state: paths.QwenCheckouts(), helper: paths.QwenNoteHelper(), launch: paths.QwenCheckoutLaunch(),
		sections: paths.QwenCheckoutSections(), skills: paths.QwenDir() + "/skills", copied: paths.QwenCheckoutSkills()}
}

var _ homeKeeper = QwenCode{}

// homeRestore removes the checkouts' copies
// ([checkoutHome.restore]) and the chats placed for the dream ([qwenUnplace]),
// and removes the debug log a run recorded ([qwenDebuggedGone]): as a run ends,
// and by the clear before every run whichever harness it runs.
func (q QwenCode) homeRestore(p Paths) string {
	return everyStep(q.checkoutHome(p).restore(), qwenDebuggedGone(p), qwenUnplace(p))
}

// writeQwenCheckouts writes what a Qwen Code run hands its checkouts with: the
// note helper's build for the box and its launch config. It reports whether
// the box got the helper: one whose machine the engine carries no build for
// starts without them, its gate saying so, unless the run asks how it ends,
// which it asks through the helper.
func writeQwenCheckouts(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths) (bool, error) {
	switch err := writeNoteHelper(ctx, box, paths.QwenNoteHelper()); {
	case errors.Is(err, errNoHelperBuild) && !qwenWiredToHold(req):
		return false, nil
	case errors.Is(err, errNoHelperBuild):
		return false, fmt.Errorf("executor: a Qwen Code run that asks how it ends asks through the note helper: %w", err)
	case err != nil:
		return false, err
	}
	launch := QwenCode{}.checkoutHome(paths).launchConfig(paths, qwenCheckouts, req.ReportedRepos)
	if err := box.WriteFile(ctx, paths.QwenCheckoutLaunch(), launch); err != nil {
		return false, fmt.Errorf("executor: writing what hands the run's repositories their instructions: %w", err)
	}
	return true, nil
}

// qwenCheckoutsHook is how the guard names the run's checkouts' hook.
const qwenCheckoutsHook = "PostToolUse(checkouts)"

// qwenCheckoutsEntry is the PostToolUse entry that runs the helper's
// qwen-nested adapter after each tool call ([qwenSettings]).
func qwenCheckoutsEntry(paths Paths) map[string]any {
	q := shellword.Quote
	return map[string]any{"matcher": "", "hooks": []any{map[string]any{
		"type": "command", "timeout": int(qwenHookTimeout / time.Second),
		"command": q(paths.QwenNoteHelper()) + " -adapter qwen-nested -config " + q(paths.QwenCheckouts()+"/nested.json"),
	}}}
}

// qwenCheckoutsGate is the part of a run's script that hands its checkouts'
// instructions and skills before Qwen Code starts ([checkoutHome.gate], which
// sets hk where the helper ran), the copies removed however the script ends, a
// teardown's signal included, and what the hook left out said. The run's
// helper first settles context.fileName (qwen_helper.mjs `checkouts`): the
// names in the launch config, and the file in [Paths.QwenInstructions] the
// sections are moved to, its line where there is none going into the skip log
// ([qwenBlankNamesSaid]).
func qwenCheckoutsGate(paths Paths) string {
	h := QwenCode{}.checkoutHome(paths)
	q := shellword.Quote
	own := q(paths.QwenInstructions())
	return "qrestore() { " + h.ended(QwenCode{}.homeRestore(paths)) + `; [ -z "${qd-}" ] || qrgone; }; trap qrestore EXIT` + "\n" +
		`trap 'end "$harness"; qrestore; trap - EXIT; exit 143' TERM; trap 'end "$harness"; qrestore; trap - EXIT; exit 130' INT; ` +
		`trap 'end "$harness"; qrestore; trap - EXIT; exit 129' HUP` + "\n" +
		"qn=$(node " + q(paths.QwenHelper()) + " checkouts " + own + " " + q(paths.QwenContextFile()) + " " +
		q(paths.QwenCheckoutLaunch()) + " < /dev/null) || " +
		unstarted("the context files Qwen Code reads could not be settled") + "\n" + h.gate() + qwenBlankNamesSaid(h) +
		"rm -rf " + own + " && mkdir -p " + own + "/.git && qf=$(cat " + q(paths.QwenContextFile()) + ") || " +
		unstarted("the run's own directory of instructions could not be made") + "\n" +
		`if [ -s "$rq" ] && [ -n "$qf" ]; then mkdir -p "$(dirname "$qf")" && mv -f "$rq" "$qf" || ` +
		unstarted("its repositories' instructions could not be put where Qwen Code reads them") + "; fi\n"
}

// qwenBlankNamesSaid is the shell putting the helper's line on context names it
// hands no launch's text under ($qn) into h's skip log, once the gate has made the state
// afresh, and only where the helper ran ($hk): without it no hook hands
// rules mid-run, and the gate has said nothing is handed.
func qwenBlankNamesSaid(h checkoutHome) string {
	return `[ -z "$qn" ] || [ -z "$hk" ] || printf '%s\n' "$qn" >> ` + shellword.Quote(h.skipped()) + " || " +
		unstarted("what the run leaves out of its repositories' instructions could not be recorded") + "\n"
}
