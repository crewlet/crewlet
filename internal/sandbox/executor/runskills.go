package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN'S SKILLS IN A DIRECTORY OF THE HOME'S (Codex, Grok Build, Hermes, Muse
// Code) are each held as any home file a run writes is ([holdHomeAt]), since two
// boxes' homes may lead to one directory: a launch removes only the skills its
// own box wrote and those dead runs left ([dropDeadSkills]), and one that
// another live run uses stays until the last of its holders ends. A list of
// names alone would not do: a run that found its text standing would lose it to
// the next launch of the box that wrote it.

// runSkill is one of a run's skills as it is written: its listed name and its
// rendered SKILL.md.
type runSkill struct {
	name string
	file []byte
}

// runSkillFiles renders the run's skills, refusing one that does not render
// before anything is written ([skillFile]).
func runSkillFiles(skills []sandbox.Skill) ([]runSkill, error) {
	out := make([]runSkill, 0, len(skills))
	for _, s := range skills {
		file, err := skillFile(s.Listed(), s.Description, s.Body)
		if err != nil {
			return nil, err
		}
		out = append(out, runSkill{name: s.Listed(), file: file})
	}
	return out, nil
}

// skillInstalls implements [memoryStore.Installs] for a harness whose launch writes each of the
// run's skills as `<listed name>/SKILL.md` in dir, a stored scope of it ([writeRunSkills]).
func skillInstalls(dir string) func(sandbox.RunRequest) (map[string]string, error) {
	return func(req sandbox.RunRequest) (map[string]string, error) {
		skills, err := runSkillFiles(req.Skills)
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(skills))
		for _, s := range skills {
			out[path.Join(dir, s.name, executorkeep.SkillFile)] = string(s.file)
		}
		return out, nil
	}
}

// CodexSkillHeld is where a Codex run holds the home's own of its skill name
// ([writeRunSkills]), GrokSkillHeld, HermesSkillHeld and MuseSkillHeld the
// other harnesses'.
func (p Paths) CodexSkillHeld(name string) string { return p.WorkDir() + "/codex-skill-" + name }

// GrokSkillHeld is [Paths.CodexSkillHeld] for a Grok Build run.
func (p Paths) GrokSkillHeld(name string) string { return p.WorkDir() + "/grok-skill-" + name }

// HermesSkillHeld is [Paths.CodexSkillHeld] for a Hermes run.
func (p Paths) HermesSkillHeld(name string) string { return p.WorkDir() + "/hermes-skill-" + name }

// MuseSkillHeld is [Paths.CodexSkillHeld] for a Muse Code run.
func (p Paths) MuseSkillHeld(name string) string { return p.WorkDir() + "/muse-skill-" + name }

// RunSkillsStaged is the directory a launch writes its skills' texts in, a
// file each under its listed name: what the home's is judged by, and what is
// copied in its place ([holdRunSkills]).
func (p Paths) RunSkillsStaged() string { return p.WorkDir() + "/run-skills" }

// RunSkillsUnchanged lists, a listed name a line, the run's skills whose file
// still read as the launch wrote it when the run gave it up
// ([releaseRunSkills]): the home's own stands there since, so nothing else
// tells a take which the run changed. A name it does not hold is of a skill
// changed, gone, or never given up.
func (p Paths) RunSkillsUnchanged() string { return p.WorkDir() + "/run-skills-unchanged" }

// skillMade marks, beside a skill's shared hold ([heldShared]), a directory
// the runs holding it made, which the last of them removes once it is empty
// ([skillDirGone]). skillIn, a random token after it, is a launch's own there
// while it takes its hold, so the directory never goes from under it. skillNew,
// the token after it, is such a directory beside its place while it is made,
// moved there with both marks in it: one a launch killed at any point leaves is
// known for a run's ([dropDeadSkills]).
const (
	skillMade = ".made"
	skillIn   = ".in."
	skillNew  = ".crewlet-new."
)

// skillNewGone is the shell function `sknew DIR` removing a [skillNew] at DIR,
// what is in it but the marks left alone.
const skillNewGone = `sknew() { rm -f "$1/SKILL.md` + heldShared + skillMade + `" "$1/SKILL.md` + heldShared + skillIn + `"*; ` +
	`rmdir "$1"; } 2> /dev/null; `

// writeRunSkills writes each of skills as `<dir>/<name>/SKILL.md`, dir being a
// skills directory of the home's and held where the run holds what stood
// there. EACH IS HELD AND WRITTEN IN ONE STEP ([holdRunSkills]): one another
// live run uses for another text refuses the launch, every skill of it given up;
// one it uses for the same text is joined, not written. The home's own at a name
// is kept and put back ([releaseRunSkills]). What dead runs of other boxes left
// in dir goes first, whatever the run is handed ([dropDeadSkills]).
func writeRunSkills(ctx context.Context, box sandbox.Sandbox, paths Paths, skills []runSkill, dir string,
	held func(name string) string) (err error) {
	res, err := box.Exec(ctx, dropDeadSkills(dir), sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: looking over %s for the skills of dead runs: %w", dir, err)
	}
	logHoldSaid(ctx, "skills", dir, res.Stderr) // which refuses the run nothing
	if len(skills) == 0 {
		return nil
	}
	if err = skillsWritable(ctx, box, skills, dir); err != nil {
		return err
	}
	for _, s := range skills {
		if err = box.WriteFile(ctx, paths.RunSkillsStaged()+"/"+s.name, s.file); err != nil {
			return fmt.Errorf("executor: staging the run's skill %q: %w", s.name, err)
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, putBackOK(context.WithoutCancel(ctx), box, releaseRunSkills(dir, held, paths),
				"giving up the skills of a run that did not start"))
		}
	}()
	res, err = box.Exec(ctx, holdRunSkills(skills, dir, held, paths), sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: holding the run's skills in %s: %w", dir, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("executor: holding the run's skills in %s: %w", dir, heldFailure(res))
	}
	logHoldSaid(ctx, "skills", dir, res.Stderr)
	return nil
}

// skillsWritable refuses skills where a write of one through the home's links
// would be ([sandbox.HomeFiles.Writable]), before anything is held: asked of
// the first, which judges dir for all, and of each something stands at.
func skillsWritable(ctx context.Context, box sandbox.Sandbox, skills []runSkill, dir string) error {
	names := make([]string, len(skills))
	for i, s := range skills {
		names[i] = s.name
	}
	res, err := box.Exec(ctx, "cd "+shellword.Quote(dir)+" 2> /dev/null || exit 0; for n in "+shellQuoteAll(names)+
		`; do if [ -e "$n" ] || [ -L "$n" ]; then printf '%s\n' "$n"; fi; done; exit 0`, sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: reading which of the run's skills stand in %s: %w", dir, err)
	}
	ask := map[string]bool{names[0]: true}
	for line := range strings.Lines(res.Stdout) {
		ask[strings.TrimSpace(line)] = true
	}
	for _, name := range names {
		if !ask[name] {
			continue
		}
		at := dir + "/" + name + "/SKILL.md"
		if err = sandbox.HomeWritable(ctx, box, at); err != nil { // which names where the home's links lead alone
			return fmt.Errorf("executor: the run's skill %s cannot be written: %w", at, err)
		}
	}
	return nil
}

// holdRunSkills is the shell holding each of skills in dir and writing its staged
// text there ([Paths.RunSkillsStaged]) under the hold's lock. An entry's fourth
// line is its text's SHA-256: what an edit is told by ([skillWrote]), and a run
// killed between its entry and its text.
func holdRunSkills(skills []runSkill, dir string, held func(string) string, paths Paths) string {
	q := shellword.Quote
	words := make([]string, 0, 2*len(skills))
	for _, s := range skills {
		sum := sha256.Sum256(s.file)
		words = append(words, s.name, hex.EncodeToString(sum[:]))
	}
	hold := holdHomeWith(`"$skl"`, `"$skh"`, holdTerms{
		reap:  heldLeaseReapKept(),
		judge: strings.NewReplacer("BOXID", q(paths.Box), "TARGET", heldTarget, "TOKEN", heldToken).Replace(skillJudge()),
		alone: skillUnheld,
		entry: `printf '%s\n%s\n%s\n%s\n' "$hn" "$h" ` + q(paths.Box) + ` "$skw"`,
		text:  `"$sks/$skn"`, settle: skillSettle(),
	})
	return strings.NewReplacer("HOLD", hold, "WORDS", shellQuoteAll(words), "DIR", q(dir), "HELD", q(held("")),
		"STAGED", q(paths.RunSkillsStaged()), "MADE", heldShared+skillMade, "INSIDE", heldShared+skillIn,
		"UNHELD", skillUnheld, "GONE", skillDirGone(), "BESIDE", skillNew).Replace(
		`( ` + skillNewGone + sameFile + `skp=HELD sks=STAGED; ski=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$ski" ] || exit 1; ` +
			`set -- WORDS; while [ -n "${1-}" ]; do skn=$1 skw=$2; shift 2; skd=DIR/$skn skl=DIR/$skn/SKILL.md skh=$skp$skn skt=....; l=$skl; ` +
			`until { [ -d "$skd" ] || { skm=DIR/BESIDE$ski; mkdir -p DIR && mkdir "$skm" && : > "$skm/SKILL.mdMADE" && ` +
			`: > "$skm/SKILL.mdINSIDE$ski" && { [ -d "$skd" ] || mv "$skm" "$skd"; }; ` +
			`sknew "$skm"; sknew "$skd/${skm##*/}"; }; : > "$sklINSIDE$ski"; } 2> /dev/null; do ` +
			`[ -n "$skt" ] || { UNHELD; }; skt=${skt#.}; done; HOLD; skr=$?; rm -f "$sklINSIDE$ski"; ` +
			`if [ "$skr" != 0 ]; then GONE; exit "$skr"; fi; done )`)
}

// sameFile is the shell function `hsame A B`, whether two files hold the same
// bytes. What is no file is none: a pipe there would be read for good.
const sameFile = `hsame() { [ -f "$1" ] && [ -f "$2" ] && hsa=$(od -An -v -tx1 "$1" 2> /dev/null) && hsb=$(od -An -v -tx1 "$2" 2> /dev/null) && [ "$hsa" = "$hsb" ]; }; `

// skillWrote is the shell function `hwrote ENTRY`, whether "$t" still reads as
// the launch whose entry it is wrote it, by the SHA-256 on its fourth line
// ([holdRunSkills]). Not known for so where no program here tells one: the
// file's time then decides alone, an edit said that may be none over one lost
// unsaid.
const skillWrote = `hwrote() { hws=; { read -r hwr && read -r hwr && read -r hwr && read -r hws; } < "$1" || :; [ -n "$hws" ] && ` +
	`hwr=$(` + copySums + `[ -n "$crs" ] && $crs < "$t" 2> /dev/null) && [ "${hwr%% *}" = "$hws" ]; }; `

// skillChanged ends the name a changed skill's text is set aside by, before the digits
// (internal/notehelper's changedMark).
const skillChanged = ".changed-"

// skillSettle is how a skill's file is settled before the person's own is given back ([settling]):
// a text that is neither that nor a holder's, by its entry ([holdRunSkills]), is somebody's
// change of the run's skill, SET ASIDE beside it as a copied skill's is ([copyAside]), by eight
// digits of its SHA-256, or all of them where another text has that name, and said. Prose holds
// nothing to merge. Where no program here tells a checksum the file goes, said as any other
// home file's edit is ([heldEdited]). The file is written by its path ([writeByPath]): the name is the
// engine's own, so a put-back writes there only where the home had a skill of its own under it.
func skillSettle() string {
	return settling(strings.NewReplacer("NOW", heldLook, "STAGE", heldShared+".lockn.", "CHANGED", skillChanged).Replace(
		// The program named in a subshell: a put-back has a variable of that name.
		`hzsum() { hxr=$(` + copySums + `[ -n "$crs" ] && $crs < "$1" 2> /dev/null) && hxr=${hxr%% *} && [ -n "$hxr" ]; }; ` +
			`hsettle() { hzd=; rm -f "$hzbNOW"; [ -f "$1" ] && [ ! -L "$1" ] && ! hsame "$2" "$1" && hzsum "$1" || return 0; ` +
			`( umask 077; cat < "$1" > "$hzbNOW" ) && hzsum "$hzbNOW" || { echo "crewlet: $4 could not be read, so it was not put back" >&2; return 1; }; ` +
			`hzd=1 hxs=$hxr hxe=; for f in "$k.d/${o:-.}" "${r:-}"; do [ -f "$f" ] || continue; hxe=1 hws=; ` +
			`{ read -r hwr && read -r hwr && read -r hwr && read -r hws; } < "$f" || :; [ "$hws" != "$hxs" ] || return 0; done; ` +
			`[ -n "$hxe" ] || return 0; hxz=${hxs#????????}; for hxn in "${hxs%"$hxz"}" "$hxs"; do hxn=$1CHANGED$hxn; ` +
			`if hhas "$hxn"; then [ -f "$hxn" ] && [ ! -L "$hxn" ] && hzsum "$hxn" && [ "$hxr" = "$hxs" ] || continue; ` +
			`else hxt=$1STAGE${hln:-0}; hcopy "$hzbNOW" "$hxt" && hmode "$1" && { [ -z "$hmo" ] || chmod "$hmo" "$hxt"; } && hours && mv -f "$hxt" "$hxn" || { echo "crewlet: $4 was changed during the run and could not be set aside, so it stays" >&2; return 1; }; fi; ` +
			`hed=; echo "crewlet: $4 was changed during the run, so that text is set aside beside it as ${hxn##*/}" >&2; return 0; done; return 0; }; `))
}

// skillUnheld is the shell failing the hold of the skill file "$l" names.
const skillUnheld = `echo "crewlet: $l was not held: its directory takes no new file" >&2; exit 1`

// skillDirGone is the shell removing the directory of the skill file "$skl"
// names where the runs holding it made it, none is left and nothing stands in
// it, never with what a person put there. The mark is put back where a new
// hold came in between. A kill between its two removals leaves the directory,
// empty and no longer known for a run's.
func skillDirGone() string {
	return strings.NewReplacer("SHARED", heldShared, "MADE", skillMade).Replace(`skk=$sklSHARED; ` +
		`if [ -f "$skkMADE" ] && [ ! -L "$skkMADE" ] && [ ! -e "$skk.d" ]; then rm -f "$skkMADE"; ` +
		`rmdir "${skl%/*}" 2> /dev/null || { set -- "$skk"*; [ ! -e "$1" ] || : > "$skkMADE"; } 2> /dev/null || :; fi`)
}

// skillJudge is the shell a skill's hold runs under its lock where live holders
// may remain ([holdTerms]). A dead run's entry, left until the person's own is
// back ("$r", [heldDeadGone]), judges nothing. An entry of this box's own is an
// earlier run's, its records lost, and goes. Where another remains, the launch
// joins only a text that is its own: every entry's, and the file's too unless
// that was never written (absent, or the home's own as held: a run killed
// between its entry and its text, [heldWrite]).
func skillJudge() string {
	return `hjo= hjx=; for f in "$k.d"/*; do [ "$f" != "$r" ] && [ -f "$f" ] && [ ! -L "$f" ] || continue; eh= ep= eb= ew=; ` +
		`{ IFS= read -r eh; IFS= read -r ep; IFS= read -r eb; IFS= read -r ew; } < "$f" || :; ` +
		`if [ "$ep" = "$h" ] && [ "$eb" = BOXID ]; then rm -f "$f"; continue; fi; hjo=1; [ "$ew" = "$skw" ] || hjx=1; done; ` +
		`[ -z "$hjo" ] || [ ! -e "$t" ] || hsame "$t" "$sks/$skn" || hsame "$t" "$k" || hjx=1; ` +
		`if [ -n "$hjx" ]; then ` +
		`rm -f "$hTARGET" "$hTOKEN"; echo "crewlet: $l is in use by another run with another text under the same name, ` +
		`so this run was not started: launch it again once that run has ended, or ` + strconv.Itoa(heldLapseSeconds/60) +
		` minutes after it was killed" >&2; exit 1; fi; `
}

// releaseRunSkills is the shell giving up every skill the box holds in dir,
// by the records it holds them by ([putBackHomeWord]): run by the run's script
// as it ends and by the clear before every run. No record of one names no
// skill, so a `crewlet:` skill the box never wrote stays. A directory the runs
// made goes with the last of them ([skillDirGone]). One that still reads as the
// launch wrote it is listed first ([Paths.RunSkillsUnchanged]).
func releaseRunSkills(dir string, held func(string) string, paths Paths) string {
	q := shellword.Quote
	return strings.NewReplacer("BACK", putBackHomeWord(`"$skl"`, `"$skh"`, paths.Box, heldLeaseReap(),
		`! hsame "$t" `+q(paths.RunSkillsStaged())+`"/$skn" || printf '%s\n' "$skn" >> `+q(paths.RunSkillsUnchanged())+`; `,
		skillSettle(), sandbox.HomeLeftSkills), "DIR", q(dir),
		"HELD", q(held("")), "SPACE", q(sandbox.SkillNamespace+":"), "GONE", skillDirGone()).Replace(
		`( ` + sameFile + `skr=0 sks= skp=HELD; for skf in "$skp"*; do { [ -e "$skf" ] || [ -L "$skf" ]; } || continue; ` +
			`skn=${skf#"$skp"}; skn=${skn%%.*}; case $skn in SPACE?*) ;; *) continue;; esac; ` +
			`case "$sks " in *" $skn "*) continue;; esac; sks="$sks $skn"; skh=$skp$skn skl=DIR/$skn/SKILL.md; ` +
			`BACK || { skr=1; continue; }; GONE; done; ` +
			`[ "$skr" = 0 ] )`)
}

// dropDeadSkills is the shell looking over the `crewlet:` skills in dir for
// ones no live run holds any more, giving back what stood there
// ([dropDeadHold]): their boxes may never launch again, and every harness that
// reads dir lists them until then. What a launch killed as it took a hold left
// of its own goes too, once as old as a lease ([skillIn], [skillNew]), now read
// where the first of them is met ([heldNow]). A skill with no hold beside it
// stays, and a failure is said alone.
func dropDeadSkills(dir string) string {
	old := `hrw=; skold() { { [ -e "$1" ] || [ -L "$1" ]; } || return 1; [ -n "$hrw" ] || { ` + heldNow(`BESIDE$$`) + `; }; ` +
		heldTime(`"$1"`) + `; ` + heldAge + `; [ "$hrg" -ge ` + strconv.Itoa(heldLapseSeconds) + ` ]; }; `
	return strings.NewReplacer("INSIDE", heldShared+skillIn, "BESIDE", shellword.Quote(dir)+"/"+skillNew, "NEW", skillNew,
		"DROP", dropDeadHold(`"$skl"`, skillSettle()), "ANY", shellword.Quote(dir)+"/"+shellword.Quote(sandbox.SkillNamespace+":"),
		"GONE", skillDirGone()).Replace(
		skillNewGone + old + `for skf in BESIDE*; do ! skold "$skf" || sknew "$skf"; done; ` +
			`for skd in ANY*; do [ -d "$skd" ] || continue; skl=$skd/SKILL.md; for skf in "$sklINSIDE"* "$skd"/NEW*; do ` +
			`skold "$skf" || continue; if [ -d "$skf" ]; then sknew "$skf"; else rm -f "$skf"; fi; done; ` +
			`DROP || continue; GONE; done; exit 0`)
}

// skillRecord reports whether name is of a record a hold of a skill's file
// keeps beside it ([heldShared], [heldLock], [skillMade]), or of what a put-back set
// aside there ([heldAside], [skillSettle]): a take names the skill the run changed
// itself, and would name what was set aside again at every later turn.
func skillRecord(name string) bool {
	if sum, is := strings.CutPrefix(name, executorkeep.SkillFile+skillChanged); is {
		return (len(sum) == 8 || len(sum) == 2*sha256.Size) && strings.Trim(sum, "0123456789abcdef") == ""
	}
	if aside, is := strings.CutPrefix(name, executorkeep.SkillFile+heldAside); is {
		return strings.Trim(aside, ".0123456789") == ""
	}
	rest, is := strings.CutPrefix(name, executorkeep.SkillFile+heldShared)
	return is && (slices.Contains([]string{"", heldNone, heldDirs, ".d", ".lock", heldLook, skillMade}, rest) ||
		slices.ContainsFunc([]string{".lock.", ".lockn.", skillIn}, func(p string) bool { return strings.HasPrefix(rest, p) }))
}

// heldSkillsShell is the shell naming, NUL-ended, each skill of scopes, stored,
// a run holds the file of ([writeRunSkills]): `H` and its directory, and `O` and
// it too where the hold keeps a text that stood there before the run's. `C` and
// it is a directory with a list of what was copied into it ([copyLists]).
func heldSkillsShell(root string, scopes []memoryListScope) string {
	var b strings.Builder
	for _, s := range scopes {
		if !s.skills {
			continue
		}
		b.WriteString(strings.NewReplacer("ANY", shellword.Quote(path.Join(root, s.dir))+"/"+shellword.Quote(sandbox.SkillNamespace+":"),
			"STANDS", sharedStands(`"$sk"`), "SHARED", heldShared, "STORED", shellword.Quote(s.stored)).Replace(
			`for skd in ANY*; do sk=$skd/SKILL.md; STANDS || continue; printf 'H%s/%s\0' STORED "${skd##*/}"; `+
				`{ [ ! -e "$skSHARED" ] && [ ! -L "$skSHARED" ]; } || printf 'O%s/%s\0' STORED "${skd##*/}"; done; `) +
			eachCopied(path.Join(root, s.dir), `printf 'C%s/%s\0' `+shellword.Quote(s.stored)+` "${skc##*/}"; `))
	}
	return b.String()
}

// eachCopied is the shell running do, commands each ended, for the list, at
// "$skc", of each skill copied into the directory dir ([copyLists]).
func eachCopied(dir, do string) string {
	return strings.NewReplacer("DIR", shellword.Quote(dir), "LISTS", copyLists, "DO", do).Replace(
		`skt=$(cd -P DIR 2> /dev/null && pwd -P) || skt=; [ -z "$skt" ] || for skc in "$sktLISTS"/* "$sktLISTS"/.[!.]* "$sktLISTS"/..?*; do ` +
			`{ [ -e "$skc" ] || [ -L "$skc" ]; } || continue; DOdone; `)
}
