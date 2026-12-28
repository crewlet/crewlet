package executor

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A nested firing runs within Hermes's own hook bound (its
// plugins.hook_callback_timeout, 30 s by default; past it Hermes drops the
// answer and skips the hook 60 s, measured) less hermesHandMargin, its own
// work after the helper and the callback's thread. Hermes's render of the
// checkouts takes what is before hermesRenderReserve, at least
// hermesRenderFloor, some 12 times its slowest (0.40 s for three checkouts,
// measured), and starts only while that reserve is left. The claim, copies
// and answer start only while hermesClaimReserve is left, some 12 times their
// 0.12 s at the full copy bound (measured), and stop at the hand's end; the
// render's reserve is twice it, so a firing that waited out a render still
// claims. A box whose hook bound is under hermesNestedTimeout has no hand.
const (
	hermesHandMargin    = 2 * time.Second
	hermesRenderReserve = 3 * time.Second
	hermesClaimReserve  = 1500 * time.Millisecond
	hermesRenderFloor   = 5 * time.Second
	hermesNestedTimeout = int((hermesHandMargin + hermesRenderReserve + hermesRenderFloor) / time.Second)
)

// hermesGateWait is the most the launch waits for Hermes to render the
// checkouts ([hermesGateCommand]), past which the run starts without them:
// 60 s. Measured on 0.23.3: 1.7 to 1.9 s for three checkouts (a 200 KB file
// among them), 1.6 s of it loading Hermes's modules, which a busy box slows
// some fourfold (its gateway stop: 0.8 s idle, 3.1 s busy). Online, the window
// resolver may try a few providers' metadata, each bounded at 5 s in its
// model_metadata.py: some 25 s at worst together. 60 s is twice that.
const hermesGateWait = 60 * time.Second

// hermesCheckouts is what a Hermes run hands a checkout below its start
// directory: what Hermes Agent 0.23.3's own code makes of it, read through the
// gate (internal/notehelper's checkoutGate; the carry script's checkout_gate),
// since Hermes scans every project file for injection and loads a checkout's
// skills only where its configuration trusts the root; the sections in the
// run's own system prompt, within the one environment variable it rides
// ([hermesSystemMaxBytes]), after the run's own text.
func hermesCheckouts(paths Paths) checkoutSpec {
	return checkoutSpec{Limit: checkoutUnlimited, Gated: true,
		Budget: &checkoutBudget{Form: "hermes", Own: []string{paths.System()}, Bytes: hermesSystemMaxBytes}}
}

// checkoutHome is where a Hermes run keeps its checkouts' instructions
// and skills ([checkoutHome]): no home file, since the script adds the
// sections to the run's system prompt itself ([hermesSystemWithCheckouts]),
// and the home's skills, each copy `<repository>:<skill>`. A launch's gate is
// [hermesLaunchHome]'s.
func (Hermes) checkoutHome(paths Paths) checkoutHome {
	h := checkoutHome{box: paths.Box, state: paths.HermesCheckouts(), helper: paths.HermesNoteHelper(),
		launch: paths.HermesCheckoutLaunch(), sections: paths.HermesCheckoutSections(), skills: paths.HermesSkills(),
		copied: paths.HermesCheckoutSkillsCopied()}
	// EACH CHECKOUT STILL WAITING AS THE RUN ENDS (one with no room, or none for its
	// skills, one past the copy bound, one Hermes could not render) named in the skip
	// log, once, with what it lacks and the files to read, from the launch's gate.
	q := shellword.Quote
	h.sayWaits = fmt.Sprintf(`if [ -f %[1]s/nested.json ] && [ ! -e %[1]s/waits-said ]; then : > %[1]s/waits-said; `+
		`%[2]s -adapter hermes-peek -left -config %[3]s < %[4]s >> %[5]s || :; fi; `,
		q(h.state), q(h.helper), q(h.launch), q(h.gateFile()), q(h.skipped()))
	return h
}

// hermesLaunchHome is [Hermes.checkoutHome] with the gate a launch of model
// asks Hermes for ([hermesGateCommand]).
func hermesLaunchHome(paths Paths, model string) checkoutHome {
	h := Hermes{}.checkoutHome(paths)
	h.gateCmd = hermesGateCommand(paths, model, hermesGateWait)
	return h
}

// hermesNestedOff marks, in the run's checkout state, a run whose plugin
// hands no checkout cloned during it, which its plugin reads.
const hermesNestedOff = "nested-off"

// hermesGateCommand is the shell asking Hermes what the checkouts bring
// before checkout-launch claims them: hermes-peek names them, the carry
// script's `gate` checks what each part of a hand reads of Hermes's code
// (CHECKOUT_INTERNALS) and renders each at the window Hermes resolves for
// model, within wait ([hermesGateWait] but in a case about it). Nothing here
// refuses the run: a moved part is left out alone, said; where nothing is left
// to hand, or the gate is late or failed, no checkout is handed and the nested
// hand is off; a short or moved hook bound turns that hand off, each said once.
// Another plugin rewriting the same tool result first takes a clone's hand's
// place: that clone is not handed during the run (never reordered). ITS ERROR
// STREAM IS A FILE OF ITS OWN: the carry's is written anew by each later call.
func hermesGateCommand(paths Paths, model string, wait time.Duration) string {
	q := shellword.Quote
	state := paths.HermesCheckouts()
	peek, gate, answer := q(state+"/peek.json"), q(state+"/gate.json"), q(state+"/gate.answer")
	errs := q(state + "/gate.err")
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`hskip() { printf 'crewlet: %%s\n' "$1" >> "$rr/skipped" && : > "$rr/%s" || exit 1; }`, hermesNestedOff)
	line(`  hnone() { hskip "no repository in the workspace is handed its instructions and skills: $1" && echo '{}' > %s || exit 1; }`,
		gate)
	line(`  if ! "$rh" -adapter hermes-peek -config %s < /dev/null > %s; then hnone 'the note helper could not name them'; else`,
		q(paths.HermesCheckoutLaunch()), peek)
	line(`  hermes --run-module cProfile -o /dev/null %s gate %s %s %s %d %s < /dev/null > %s 2> %s & hw=$!`,
		q(paths.HermesCarry()), peek, gate, q(model), hermesNestedTimeout, errs, answer, errs)
	line(`  i=0; while kill -0 "$hw" 2> /dev/null && [ "$i" -lt %d ]; do sleep 0.1; i=$((i+1)); done`,
		int(wait/(100*time.Millisecond)))
	line(`  if kill -0 "$hw" 2> /dev/null; then kill -s KILL "$hw" 2> /dev/null; wait "$hw" 2> /dev/null; hg=late; else wait "$hw"; hg=$(tail -n 1 %s); fi`,
		answer)
	line(`  case "$hg" in`)
	line(`  'crewlet-carry ok') ;;`)
	line(`  'crewlet-carry off '*) hskip "a repository cloned during the run is not handed its instructions and skills: ${hg#crewlet-carry off }";;`)
	line(`  'crewlet-carry moved '*) hnone "Hermes Agent $n moved what the runner reads of its code (${hg#crewlet-carry moved })";;`)
	line(`  late) hnone "Hermes Agent $n did not say within %d seconds what they bring";;`, int(wait/time.Second))
	line(`  *) hnone "Hermes Agent $n could not say what they bring (its error stream is in %s)";;`, strings.Trim(errs, "'"))
	line(`  esac`)
	b.WriteString(`  fi`)
	return b.String()
}

// hermesSystemWithCheckouts is the shell writing the system prompt the run
// launches and renews its session with ([Paths.HermesSystem]): its own text,
// then the checkouts' sections apart by a blank line, as the launch's budget
// counts them; nothing where neither is there.
func hermesSystemWithCheckouts(paths Paths) string {
	q := shellword.Quote
	own, sections, all := q(paths.System()), q(paths.HermesCheckoutSections()), q(paths.HermesSystem())
	return fmt.Sprintf(`rm -f %[3]s; if [ -s %[2]s ]; then { if [ -s %[1]s ]; then printf '%%s\n\n' "$(cat %[1]s)"; fi; cat %[2]s; } > %[3]s || exit 1; elif [ -s %[1]s ]; then cp %[1]s %[3]s || exit 1; fi
`, own, sections, all)
}

var _ homeKeeper = Hermes{}

// homeRestore puts back what a killed Hermes run left in the home ([hermesPutBack]),
// and what a save left of its settings ([hermesTidy]), each whatever came of the
// other ([everyStep]), run by the clear before every run, whichever harness it runs.
func (Hermes) homeRestore(p Paths) string { return everyStep(hermesPutBack(p), hermesTidy(p)) }

// hermesPutBack removes a run's copies in the home's skills ([checkoutHome.restore])
// and gives up its own there ([releaseRunSkills]): what its script does as its client
// stops, the settings only after its pack.
func hermesPutBack(p Paths) string {
	return everyStep(Hermes{}.checkoutHome(p).restore(), releaseRunSkills(p.HermesSkills(), p.HermesSkillHeld, p))
}

// hermesNestedHand is the plugin's settings for a nested firing: the note
// helper, the config checkout-launch wrote (beside which the gate may mark the
// hand off, [hermesNestedOff]), the carry script it renders checkouts with,
// and the seconds it leaves of Hermes's hook bound and holds back from a
// render and for a claim ([hermesHandMargin], [hermesRenderReserve],
// [hermesClaimReserve]).
type hermesNestedHand struct {
	Helper        string  `json:"helper"`
	Config        string  `json:"config"`
	Carry         string  `json:"carry"`
	Margin        float64 `json:"margin"`
	RenderReserve float64 `json:"render_reserve"`
	ClaimReserve  float64 `json:"claim_reserve"`
}

// hermesNested is the plugin's [hermesNestedHand] for a run in paths.
func hermesNested(paths Paths) *hermesNestedHand {
	return &hermesNestedHand{Helper: paths.HermesNoteHelper(), Config: paths.HermesCheckouts() + "/nested.json",
		Carry: paths.HermesCarry(), Margin: hermesHandMargin.Seconds(), RenderReserve: hermesRenderReserve.Seconds(),
		ClaimReserve: hermesClaimReserve.Seconds()}
}
