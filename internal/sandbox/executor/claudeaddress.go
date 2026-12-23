package executor

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN SIGNS IN AT ITS ENTRY'S ADDRESS, whatever a settings file
// names but a managed one, its operator's policy. Claude Code assigns every settings
// source's `env` over the environment it was started with, and the run's `--settings`
// after a home's, a repository's and the local file's ([claudeSettingsPin]), so the
// script writes there, as the harness starts, where that environment sends its calls:
// an image's address holds as the entry's and `role.sandbox.env`'s do, which the
// engine alone could not tell. ONLY WHERE THE LAUNCH BRINGS A SIGN-IN: a run signed in
// by what stands in its home keeps the home's address. A cloud's region and project, a
// proxy, a certificate and a header stay the file's. Measured on 2.1.112, 2.1.310 and
// 2.1.357.

// claudeAddressHolder is the key that stands in a settings file's `env` for the
// addresses the script writes in its place ([claudeAddressPin]). It sorts before
// every variable's name, so whatever else the block holds follows it.
const claudeAddressHolder = "@CREWLET_ADDRESSES@"

// claudeOwnAddress is where Claude Code calls with no ANTHROPIC_BASE_URL, pinned
// where the launch names none. NOT BLANK, which Claude Code reads as this same
// address: its commands inherit the block, and a program of the agent's on one
// of Anthropic's SDKs takes a blank for an address and calls nothing.
const claudeOwnAddress = "https://api.anthropic.com"

// AWS's SDKs read a service's own endpoint before AWS_ENDPOINT_URL, and that before a
// configuration file's; a blank one is read as none, so a service's is never written
// blank where its address is known (measured on 2.1.357). [claudeAWSKey] is what
// marks a route its SDKs sign in, by keys or by [claudeAWSIdentity], a file exchanged
// for keys at AWS's token service.
const (
	claudeAWSEndpoint = "AWS_ENDPOINT_URL"
	claudeAWSToken    = claudeAWSEndpoint + "_STS"
	claudeAWSKey      = "AWS_ACCESS_KEY_ID"
	claudeAWSIdentity = "AWS_WEB_IDENTITY_TOKEN_FILE"
)

// claudeAddresses defines, for a run's script, `claddr`, which prints the
// addresses as members of a JSON object, a line each, its first argument after
// the last, and nothing where the launch brings no sign-in. seeded is a launch
// that put its entry's login into the box's home, a sign-in no variable shows, and
// configDir the run's configuration directory.
//
// EVERY NAME IS THE PROFILE'S ([harnessprofile.Profile.SignInRoutes]), so a new
// route is held as it is declared. Every route's switch is pinned; an address,
// only while its route is on, since no other is read, AWS's by [claudeAWSPins].
// What signs a route behind a switch counts while the route is on or its address is
// set, as it does to the engine: a cloud's keys are other tools' too.
func claudeAddresses(configDir string, seeded bool) string {
	signed := ""
	if seeded {
		signed = "1"
	}
	return `caval() { eval "cv=\${$1:-}"; }
caon() { caval "$1"; case $cv in ''|0|[Ff][Aa][Ll][Ss][Ee]|[Nn][Oo]|[Oo][Ff][Ff]) return 1 ;; esac; }
caany() { for cn; do caval "$cn"; [ -z "$cv" ] || return 0; done; return 1; }
caput() { printf '"%s": "%s"%s\n' "$1" "$(printf '%s' "$2" | tr -d '\000-\037\177' | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g')" "$3"; }
capin() { caval "$1"; caput "$1" "${cv:-$2}" "$3"; }
` + claudeAWSFiles(configDir) + `claddr() { casig=` + signed + "\n" + claudeRoutes() + "}\n"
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
		if slices.Contains(r.MaySign, claudeAWSKey) {
			fmt.Fprintf(&signs, "if caon %s && caany %s; then casig=1; fi\n", r.Switch, claudeAWSIdentity)
		}
		fmt.Fprintf(&pins, "capin %s '' ,\n", r.Switch)
		for _, name := range r.Address {
			if !always[name] {
				fmt.Fprintf(&pins, "if caon %s; then capin %s '' ,; fi\n", r.Switch, name)
			}
		}
	}
	return signs.String() + "[ -n \"$casig\" ] || return 0\n" + pins.String() +
		claudeAWSPins(profile.SignInRoutes) + own.String()
})

// claudeAWSFiles defines what AWS's pins ask of the run's files. `casaid` is a variable as
// Claude Code has it: the last settings file's to name it, a checkout's trusted or not, else
// the environment's (measured on 2.1.357). `caown` writes the path of the one of AWS's files
// the run reads AT ITS START, so its SDK reads that one, with $ce set where it may name an
// endpoint: it mentions one, or a settings file chose it, but for a managed one; $ci is its
// profile's region, one indented (a nested setting's, if not a stray) passed over.
//
// `caregion` leaves the run's region in $cr, its hosts' end in $ch: the settings' or the
// environment's, else the AWS files'; where its hosts are not known, the environment's own,
// else us-east-1, Claude Code's default. NEVER NONE, nor a host made of a name not known. By
// another region's address the run would call a model its own region does not have.
func claudeAWSFiles(configDir string) string {
	own := shellword.Quote(configDir+"/settings.json") + ` "$PWD/.claude/settings.json" "$PWD/.claude/settings.local.json"`
	managed := strings.Join(claudeManagedSettings, " ")
	var b strings.Builder
	fmt.Fprintf(&b, `cafiles() { cn=$1; cy=1; shift; for cf; do [ -f "$cf" ] || continue
cx=$({ tr '\n' ' ' < "$cf"; echo; } 2> /dev/null | sed -n 's/.*"'"$cn"'"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/=\1/p')
[ -z "$cx" ] || { cv=${cx#=}; cy=0; }; done; return $cy; }
casaid() { caval "$1"; cafiles "$1" %[1]s %[2]s; }
caown() { caval "$1"; cl=; if cafiles "$1" %[1]s; then cl=1; fi; cg=1; if cafiles "$1" %[2]s; then cg=; fi
cv=$(printf '%%s' "$cv" | sed 's,\\/,/,g'); case $cv in '') cv=${HOME:-}/.aws/$2 ;; '~/'*) cv=${HOME:-}/${cv#??} ;; /*) ;; *) cv=$PWD/$cv ;; esac
[ -n "$cl" ] || { [ -f "$cv" ] && grep -qF endpoint_url "$cv" 2> /dev/null; } || cg=
[ -z "$cg" ] || ce=1; caput "$1" "$cv" ,
[ -f "$cv" ] || return 0; cv=$(cp=$cp awk '/^[ \t]*\[/ { s = $0; sub(/^[ \t]*\[[ \t]*/, "", s); sub(/[ \t]*\].*/, "", s); sub(/^profile[ \t]+/, "", s); gsub(/["\047]/, "", s); next }
s == ENVIRON["cp"] && /^region[ \t]*=/ { v = $0; sub(/^[^=]*=/, "", v); sub(/[ \t][#;].*/, "", v) } END { print v }' "$cv" 2> /dev/null); [ -z "$cv" ] || ci=$cv; }
caregion() { cr=; for ck in AWS_DEFAULT_REGION AWS_REGION; do casaid "$ck" || :; [ -z "$cv" ] || cr=$cv; done
caknown "${cr:-$ci}" || caknown "${AWS_REGION:-${AWS_DEFAULT_REGION:-}}" || caknown us-east-1; }
caknown() { cr=$(printf '%%s' "$1" | tr -d '[:space:]'); ch=
`, own, managed)
	for _, p := range harnessprofile.AWSPartitions() {
		fmt.Fprintf(&b, "if printf '%%s\\n' \"$cr\" | grep -qE %s; then ch=%s; fi\n", shellword.Quote(p.Regions), p.Domain)
	}
	return b.String() + "[ -n \"$ch\" ]; }\n"
}

// claudeAWSPins writes, WHILE A ROUTE OF AWS'S IS ON, WHATEVER THE FILES SAY, what
// sends its calls and its sign-in: each endpoint of a service it calls, its token
// service among them, as the environment has it, blank where it has none; the AWS files
// the run reads (`caown`); and FIPS and dualstack hosts where the environment asks for
// them. No settings file has to be read right for that, nor to stay as it was.
//
// Blank leaves an endpoint of AWS's own files standing. So where one may name one, a
// service has the environment's AWS_ENDPOINT_URL, a managed file's before it, else an
// address of AWS's (`caregion`), and is never blank. NOT IN EVERY RUN: the agent's own commands inherit it,
// and one for another region is refused there, as FIPS and dualstack hosts are by AWS's
// SDKs beside any endpoint (measured on 2.1.357).
func claudeAWSPins(routes []harnessprofile.SignInRoute) string {
	var services, aws []string
	on := map[string][]string{} // the switches of the routes that call each
	for _, r := range routes {
		var ends []string
		for _, name := range r.Endpoint {
			if strings.HasPrefix(name, claudeAWSEndpoint+"_") {
				ends = append(ends, name)
			}
		}
		if slices.Contains(r.MaySign, claudeAWSKey) && !slices.Contains(ends, claudeAWSToken) {
			ends = append(ends, claudeAWSToken)
		}
		if r.Switch == "" || len(ends) == 0 {
			continue
		}
		aws = append(aws, "caon "+r.Switch)
		for _, name := range ends {
			if on[name] == nil {
				services = append(services, name)
			}
			on[name] = append(on[name], "caon "+r.Switch)
		}
	}
	if len(aws) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, `if %s; then casaid AWS_PROFILE || :; cp=${cv:-default}; ce=; ci=; caown AWS_CONFIG_FILE config; caown AWS_SHARED_CREDENTIALS_FILE credentials
for ck in AWS_USE_FIPS_ENDPOINT AWS_USE_DUALSTACK_ENDPOINT; do caval "$ck"; [ "$cv" != true ] || { ce=; caput "$ck" true ,; }; done
[ -z "$ce" ] || caregion; capin %s '' ,; caval %[2]s; cafiles %[2]s %[3]s || :; cg=$cv
`, strings.Join(aws, " || "), claudeAWSEndpoint, strings.Join(claudeManagedSettings, " "))
	for _, name := range services {
		service := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, claudeAWSEndpoint+"_")), "_", "-")
		fmt.Fprintf(&b, `if %s; then if [ -n "$ce" ]; then capin %s "${cg:-https://%s.$cr.$ch}" ,; else capin %[2]s '' ,; fi; fi
`, strings.Join(on[name], " || "), name, service)
	}
	return b.String() + "fi\n"
}

// claudeAddressPin is the script's step, before Claude Code starts, that writes
// the addresses ([claudeAddresses]) over [claudeAddressHolder]'s line in the
// chosen settings ($cs). Where it writes none and the block holds nothing else, the
// block goes too, so such a run is handed no `env`. [claudeSettings] puts the block
// before another field, so its last line ends in a comma. A copy that cannot be
// written refuses the run.
func claudeAddressPin(configDir string, seeded bool) string {
	h := shellword.Quote(claudeAddressHolder)
	return claudeAddresses(configDir, seeded) + `if grep -qF ` + h + ` "$cs"; then case $(grep -F ` + h + ` "$cs") in *,) ca=, ;; *) ca= ;; esac
( umask 077; { sed '/` + claudeAddressHolder + `/,$d' "$cs" && claddr "$ca" && sed '1,/` + claudeAddressHolder + `/d' "$cs"; } > "$cs.ad" && sed -e '/^  "env": {$/{' -e N -e '/\n  },$/d' -e '}' "$cs.ad" > "$cs.ae" && mv -f "$cs.ae" "$cs" && rm -f "$cs.ad" ) || { echo 'crewlet: the run'"'"'s Claude Code settings could not be given its entry'"'"'s address, so the run does not start' >&2; exit 1; }
fi
`
}
