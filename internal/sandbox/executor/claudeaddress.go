package executor

import (
	"fmt"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN SIGNS IN AT ITS ENTRY'S ADDRESS, whatever a settings file
// names. Claude Code assigns every settings source's `env` over the environment
// it was started with, and the run's `--settings` after a home's, a
// repository's and the local file's ([claudeSettingsPin]), so the script writes
// there, as the harness starts, where that environment sends its calls: an
// image's address holds as the entry's and `role.sandbox.env`'s do, which the
// engine alone could not tell. ONLY WHERE THE LAUNCH BRINGS A SIGN-IN: a run
// signed in by what stands in its home keeps the home's address. A cloud's
// region and project, a proxy, a certificate and a header stay the file's.
// Measured on 2.1.112, 2.1.310 and 2.1.357.

// claudeAddressHolder is the key that stands in a settings file's `env` for the
// addresses the script writes in its place ([claudeAddressPin]). It sorts before
// every variable's name, so whatever else the block holds follows it.
const claudeAddressHolder = "@CREWLET_ADDRESSES@"

// claudeOwnAddress is where Claude Code calls with no ANTHROPIC_BASE_URL, pinned
// where the launch names none. NOT BLANK, which Claude Code reads as this same
// address: its commands inherit the block, and a program of the agent's on one
// of Anthropic's SDKs takes a blank for an address and calls nothing.
const claudeOwnAddress = "https://api.anthropic.com"

// claudeAddresses defines, for a run's script, `claddr`, which prints the
// addresses as members of a JSON object, a line each, its first argument after
// the last, and nothing where the launch brings no sign-in. seeded is a launch
// that put its entry's login into the box's home, a sign-in no variable shows.
//
// EVERY NAME IS THE PROFILE'S ([harnessprofile.Profile.SignInRoutes]), so a new
// route is held as it is declared. Every route's switch is pinned; an address,
// only while its route is on, since no other is read. What signs a route behind
// a switch counts while the route is on or its address is set, as it does to the
// engine: a cloud's keys are other tools' too.
func claudeAddresses(seeded bool) string {
	signed := ""
	if seeded {
		signed = "1"
	}
	return `caval() { eval "cv=\${$1:-}"; }
caon() { caval "$1"; case $cv in ''|0|[Ff][Aa][Ll][Ss][Ee]|[Nn][Oo]|[Oo][Ff][Ff]) return 1 ;; esac; }
caany() { for cn; do caval "$cn"; [ -z "$cv" ] || return 0; done; return 1; }
capin() { caval "$1"; cv=$(printf '%s' "${cv:-$2}" | tr -d '\000-\037\177' | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'); printf '"%s": "%s"%s\n' "$1" "$cv" "$3"; }
claddr() { casig=` + signed + "\n" + claudeRoutes() + "}\n"
}

// claudeRoutes is the body of `claddr`: whether the launch signs the run in, by
// each route, then the pins. The route with no switch, Anthropic's own, comes
// last, as its address is always printed.
var claudeRoutes = sync.OnceValue(func() string {
	profile, ok := harnessprofile.Builtin(ClaudeCodeName)
	if !ok {
		panic("executor: no profile for " + ClaudeCodeName)
	}
	var signs, pins, own strings.Builder
	list := func(names []string) string { return strings.Join(names, " ") }
	always := map[string]bool{}
	for _, r := range profile.SignInRoutes {
		if r.Switch != "" {
			continue
		}
		fmt.Fprintf(&signs, "if caany %s || { caany %s && caany %s; }; then casig=1; fi\n",
			list(r.Signs), list(r.Address), list(r.MaySign))
		for _, name := range r.Address {
			always[name] = true
			fmt.Fprintf(&own, "capin %s %s \"$1\"\n", name, claudeOwnAddress)
		}
	}
	for _, r := range profile.SignInRoutes {
		if r.Switch == "" {
			continue
		}
		fmt.Fprintf(&signs, "if { caon %s || caany %s; } && caany %s %s; then casig=1; fi\n",
			r.Switch, list(r.Address), list(r.Signs), list(r.MaySign))
		fmt.Fprintf(&pins, "capin %s '' ,\n", r.Switch)
		for _, name := range r.Address {
			if !always[name] {
				fmt.Fprintf(&pins, "if caon %s; then capin %s '' ,; fi\n", r.Switch, name)
			}
		}
	}
	return signs.String() + "[ -n \"$casig\" ] || return 0\n" + pins.String() + own.String()
})

// claudeAddressPin is the script's step, before Claude Code starts, that writes
// the addresses ([claudeAddresses]) over [claudeAddressHolder]'s line in the
// chosen settings ($cs). Where it writes none and the block holds nothing else, the
// block goes too, so such a run is handed no `env`. [claudeSettings] puts the block
// before another field, so its last line ends in a comma. A copy that cannot be
// written refuses the run.
func claudeAddressPin(seeded bool) string {
	h := shellword.Quote(claudeAddressHolder)
	return claudeAddresses(seeded) + `if grep -qF ` + h + ` "$cs"; then case $(grep -F ` + h + ` "$cs") in *,) ca=, ;; *) ca= ;; esac
( umask 077; { sed '/` + claudeAddressHolder + `/,$d' "$cs" && claddr "$ca" && sed '1,/` + claudeAddressHolder + `/d' "$cs"; } > "$cs.ad" && sed -e '/^  "env": {$/{' -e N -e '/\n  },$/d' -e '}' "$cs.ad" > "$cs.ae" && mv -f "$cs.ae" "$cs" && rm -f "$cs.ad" ) || { echo 'crewlet: the run'"'"'s Claude Code settings could not be given its entry'"'"'s address, so the run does not start' >&2; exit 1; }
fi
`
}
