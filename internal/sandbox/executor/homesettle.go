package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// homeSettings is a harness's settings file in the box's home as a run holds it: the
// harness by the name [homesettings.For] has for it, the file, where it is held, the
// run's note helper, which tells the run's entries from a person's change, and the box.
type homeSettings struct{ harness, live, held, helper, home, box string }

func (p Paths) codexSettings() homeSettings {
	return homeSettings{"codex", p.CodexLiveConfig(), p.CodexHomeConfig(), p.CodexNoteHelper(), p.Home, p.Box}
}

func (p Paths) copilotSettings() homeSettings {
	return homeSettings{"copilot", p.CopilotSettings(), p.CopilotHeldSettings(), p.CopilotNoteHelper(), p.Home, p.Box}
}

func (p Paths) grokSettings() homeSettings {
	return homeSettings{"grok", p.GrokConfig(), p.GrokConfigBox(), p.GrokNoteHelper(), p.Home, p.Box}
}

func (p Paths) kimiSettings() homeSettings {
	return homeSettings{"kimi-code", p.KimiMCPConfig(), p.KimiHomeMCPConfig(), p.KimiNoteHelper(), p.Home, p.Box}
}

func (p Paths) museSettings() homeSettings {
	return homeSettings{"muse-code", p.MuseSettings(), p.MuseHeldSettings(), p.MuseNoteHelper(), p.Home, p.Box}
}

// putBack is the shell putting the file back once its run has stopped ([putBackHome]).
func (s homeSettings) putBack() string { return putBackHome(s.live, s.held, s.box, s.settle()) }

// The records a settings file's hold keeps beside the copy given back, "$k" or a run's own:
//
//   - heldRan, a directory, is the last launch's: `launched`, the file as it wrote it, `from`,
//     the person's own it wrote it over, and `was`, the file as it stood before, each missing
//     for no file. `whole` says the write was over. It is made beside its place, `ready` last, and moved there.
//   - heldLook is the file as a look read it, heldOut what the copy is to be.
//   - heldGave marks a put-back writing the copy into the file: what stands there may be
//     its beginning.
//   - heldRuns lists the homes of the runs that held the file, a line each.
//   - heldFrom is a private hold's own copy as it was made, a look since having changed it.
//
// EACH MAY HOLD A RUN'S BRIDGE TOKEN, so all are their owner's alone and go with the copy.
const (
	heldRan  = ".ran"
	heldLook = ".now"
	heldOut  = ".out"
	heldGave = ".gave"
	heldRuns = ".runs"
	heldFrom = ".from"
)

// unsettled is what a hold of anything but a settings file does at each step [homeSettings.settle]
// has: `hgiven` is `hback` alone.
const unsettled = `hzd= hzn=; hzrm() { :; }; hzgone() { :; }; hzruns() { :; }; hzsync() { :; }; hzstill() { :; }; hzmark() { :; }; ` +
	`hgiven() { hback "$@"; }; `

// settling is the shell functions of a put-back that settles what it finds before it writes, own
// being its `hsettle` ([homeSettings.settle], [skillSettle]):
//
//   - `hgiven FILE COPY NONE NAMED` settles, then gives FILE back ([heldBack]), and again where
//     FILE was saved in between (hzn), its records gone once that is done.
//   - `hzstill FILE`: FILE still reads as the look read it, heldLook.
func settling(own string) string {
	return strings.NewReplacer("RANNEW", heldRan+".new", "RAN", heldRan, "NOW", heldLook, "OUT", heldOut, "GAVE", heldGave,
		"RUNS", heldRuns, "FROM", heldFrom).Replace(
		`hzrm() { for hzf in NOW OUT GAVE RANNEW RAN RUNS FROM; do ! hhas "$hzb$hzf" || `+removeAny(`"$hzb$hzf"`)+`; done; }; `+
			`hzgone() { hzb=$k; ! hours || hzrm; }; `+
			`hzstill() { [ -n "$hzd" ] || return 0; if [ -e "$hzbNOW" ]; then hsame "$hzbNOW" "$1"; else ! hhas "$1"; fi; }; `+
			`hgiven() { hzi=0 hzb=$2; while :; do hzn=; hsettle "$1" "$2" "$3" "$4" || return 1; hzq=0; hback "$1" "$2" "$3" "$4" || hzq=$?; hzb=$2; `+
			`if [ "$hzq" = 0 ]; then hours || return 1; hzrm; hzd=; return 0; fi; [ -n "$hzn" ] || return "$hzq"; hzi=$((hzi+1)); `+
			`[ "$hzi" -lt 5 ] || { echo "crewlet: $4 was not put back: it kept changing" >&2; return 1; }; done; }; `) + own
}

// settle is the shell functions by which a settings file's put-back keeps what somebody
// changed in it during a run. BEFORE THE FILE IS WRITTEN, THE COPY IS WHAT CHANGES (`hsettle`): it
// takes the change up, by the last launch's record, and then goes back as any copy does. So a
// put-back cut short at any step is finished by the next, which finds nothing more to take up.
//
//   - `hsettle FILE COPY NONE NAMED` ([settling]): the file as last launched, or before it, says nothing
//     (a launch cut short left it so); one deleted stays deleted; else the note helper says what
//     COPY is to be, and what is not kept. Without it COPY stands, and that is said.
//   - `hzsync` gives the run's own copy what the shared one took up, before that goes.
func (s homeSettings) settle() string {
	q := shellword.Quote
	return settling(strings.NewReplacer("HARNESS", q(s.harness), "HELPER", q(s.helper), "HOME", q(s.home), "RAN", heldRan,
		"NOW", heldLook, "OUT", heldOut, "GAVE", heldGave, "RUNS", heldRuns, "NONE", heldNone).Replace(
		`hzruns() { ( umask 077; printf '%s\n' HOME >> "$kRUNS" ) 2> /dev/null || :; }; hzmark() { : > "$hzbGAVE"; }; ` +
			`hzcut() { [ -f "$1" ] && hzx=$(od -An -v -tx1 "$1" 2> /dev/null) && hzy=$(od -An -v -tx1 "$2" 2> /dev/null) || return 1; case $hzx in "$hzy"*) return 0;; esac; return 1; }; ` +
			`hzsync() { if [ -e "$kNONE" ]; then [ -e "$crn" ] || : > "$crn" || return 1; rm -f "$crh"; elif [ -f "$k" ] && ! hsame "$k" "$crh"; then hcopy "$k" "$crp" && mv -f "$crp" "$crh" && rm -f "$crn"; fi; }; ` +
			`hsettle() { hzd= hzr=$hzbRAN; rm -f "$hzbNOW" "$hzbOUT"; [ -e "$hzr" ] || [ ! -e "$hzr.new/ready" ] || mv -f "$hzr.new" "$hzr" || return 1; ` +
			`[ ! -L "$1" ] && { [ ! -e "$1" ] || [ -f "$1" ]; } && { [ -f "$2" ] || [ -e "$3" ]; } || return 0; hzd=1; ` +
			`if [ ! -e "$1" ]; then [ -f "$2" ] && [ ! -e "$3" ] || return 0; ` +
			`if [ -d "$hzr" ]; then [ -e "$hzr/launched" ] || return 0; [ -e "$hzr/whole" ] || [ -e "$hzr/was" ] || return 0; fi; ` +
			`: > "$3" && rm -f "$2" || return 1; hed=; echo "crewlet: $4 was deleted during the run, and stays so" >&2; return 0; fi; ` +
			`( umask 077; cat < "$1" > "$hzbNOW" ) || { echo "crewlet: $4 could not be read, so it was not put back" >&2; return 1; }; ` +
			`if [ ! -e "$3" ] && { hsame "$2" "$hzbNOW" || { [ -e "$hzbGAVE" ] && hzcut "$2" "$hzbNOW"; }; }; then return 0; fi; ` +
			`if [ -f "$hzr/launched" ] && hsame "$hzr/launched" "$hzbNOW"; then hed=; return 0; fi; ` +
			`if [ -d "$hzr" ] && [ ! -e "$hzr/whole" ]; then ` +
			`if { [ -f "$hzr/was" ] && hsame "$hzr/was" "$hzbNOW"; } || hzcut "$hzr/launched" "$hzbNOW"; then hed=; return 0; fi; fi; ` +
			`hzc=1; if [ -f HELPER ] && [ ! -L HELPER ]; then chmod 700 HELPER 2> /dev/null; hzc=0; HELPER -adapter settings-back -harness HARNESS -home HOME -base "$hzb" -kept "$2" -none "$3" ` +
			`-now "$hzbNOW" -out "$hzbOUT" -file "$1" -say "$4" < /dev/null || hzc=$?; fi; hours || return 1; ` +
			`case $hzc in 0) ;; 10) if [ -f "$2" ] && [ ! -e "$3" ]; then hmode "$2"; else hmode "$1"; fi; [ -z "$hmo" ] || chmod "$hmo" "$hzbOUT" 2> /dev/null; mv -f "$hzbOUT" "$2" && rm -f "$3" || return 1;; ` +
			`11) : > "$3" && rm -f "$2" || return 1;; ` +
			`*) echo "crewlet: $4 no longer reads as the run left it, and is given back as it was before: this box's note helper, which tells a change of yours from the run's, is missing or failed. If you changed it, make that change again" >&2;; ` +
			`esac; hed=; return 0; }; `))
}

// launchedStands defines a run's script's `ownhome`, which has the home's
// settings file hold what this run's launch wrote ([Paths.LaunchedSettings]) before the
// harness reads it, whatever another launch over one linked file, or a person, wrote there
// meanwhile: a person's change is taken up first ([homeSettings.settle]). THE RECORD COMES
// BEFORE THE WRITE ([heldRan]), so that wherever the run is killed the put-back knows whose
// text it finds. All of it under the shared hold's lock where one stands ([heldLock]), asked
// for before each write (`hstays`, [underHold]), or the script ends naming the file. A link
// where the launch left no file is another run's end's, so the script ends. A copy made here
// is its owner's alone, since THE FILE HOLDS THE RUN'S BRIDGE TOKEN. What a launch writes after
// the last look is not seen: no harness says when it has read it.
func launchedStands(s homeSettings, paths Paths) string {
	q := shellword.Quote
	return strings.NewReplacer("RECORD", q(paths.LaunchedSettings()), "NOFILE", q(paths.LaunchedSettings()+heldNone),
		"HOLD", underHold(s.live, s.held, "$l was not looked at, so the run was not started"), "SETTLE", s.settle(),
		"HELD", q(s.held), "PLACE", q(s.held+heldPlace), "FROM", heldFrom, "NOW", heldLook, "RAN", heldRan, "NONE", heldNone,
	).Replace(`ownhome() { ( HOLD; ` + sameFile + heldCopy + homePlaces + `SETTLE hours() { hstays; }; hzd= hzt=; ` +
		`if [ -n "$hln" ]; then hzt=${k%` + heldShared + `} hzk=$k hzs=HELD; else hzk=HELD hzs=HELDFROM; ! [ -f PLACE ] || { read -r hzt; read -r hzt; IFS= read -r hzt; } < PLACE || :; ` +
		`[ -e "$hzs" ] || [ ! -f HELD ] || ( umask 077; cat < HELD > "$hzs" ) || exit 1; fi; [ -n "$hzt" ] || hzt=$l; hzb=$hzk hzr=$hzkRAN; ` +
		`hzas() { if [ -e NOFILE ]; then [ ! -e "$1" ]; else hsame RECORD "$1"; fi; }; ` +
		`hzput() { rm -rf "$hzr.new"; ( umask 077; mkdir "$hzr.new" && { [ -e NOFILE ] || cat < RECORD > "$hzr.new/launched"; } && { [ ! -f "$hzs" ] || cat < "$hzs" > "$hzr.new/from"; } && ` +
		`{ [ ! -f "$hzbNOW" ] || cat < "$hzbNOW" > "$hzr.new/was"; } && : > "$hzr.new/ready" ) && hstays && rm -rf "$hzr" && mv -f "$hzr.new" "$hzr"; }; ` +
		`hzi=0; until [ -e "$hzr/whole" ] && hzas "$hzr/launched" && hzas "$l"; do hzi=$((hzi+1)); [ "$hzi" -le 5 ] && hsettle "$hzt" "$hzk" "$hzkNONE" "$l" && hzput && ` +
		// The last look comes right before the write: a save between them is lost.
		`if ! hzas "$l"; then if { [ -e NOFILE ] && [ -L "$l" ]; } || ! { [ -e "$l" ] || { dirup "$l"; mkdir -p "$dru"; }; } || ! hstays; then false; ` +
		`elif ! hzstill "$hzt"; then continue; elif [ -e NOFILE ]; then rm -f "$l"; else ( umask 077; cat < RECORD > "$l" ); fi; fi && : > "$hzr/whole" || ` +
		`{ echo "crewlet: $l is no longer as this run's launch wrote it, and could not be written again, so the run was not started: launch it again" >&2; exit 1; }; done ) || exit 1; }
`)
}

// installLaunched has the home's settings file hold body, as the run's script does again
// before its harness starts ([launchedStands]): for a launch that asks the harness about it.
func installLaunched(ctx context.Context, box sandbox.Sandbox, s homeSettings, paths Paths, body []byte) error {
	if err := recordLaunched(ctx, box, paths, append([]byte{}, body...)); err != nil {
		return err
	}
	res, err := sourced(ctx, box, paths, launchedStands(s, paths)+"ownhome")
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, heldDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: writing the box home's %s for the run: %w", s.live, err)
	}
	logHoldSaid(ctx, "file", s.live, res.Stderr)
	return nil
}
