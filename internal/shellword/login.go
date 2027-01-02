package shellword

import "strings"

// HostPathVar is the variable that hands a box on the engine's own host the engine's PATH
// ([LoginPath]). Every other box has a PATH of its own, and no such variable.
const HostPathVar = "CREWLET_HOST_PATH"

// LoginPath opens whatever runs in a login shell of a box: PATH as the profile left it, and behind
// that the engine's own ([HostPathVar]). A PROFILE REPLACES PATH (Debian's /etc/profile does), so what
// the engine finds would be missing in a box on its own host, such as a harness in ~/.local/bin, where
// its maker's installer puts it.
const LoginPath = `PATH="$PATH${` + HostPathVar + `:+:$` + HostPathVar + `}"; export PATH; `

// LoginReady is the line [Login] prints between what the login profile printed and what
// its script does.
const LoginReady = "crewlet-login-shell-ready"

// Login is the command running script in a login shell, as a harness starts, after
// [LoginReady] on a line of its own: a profile may print too, with or without a line end.
// [LoginSaid] reads what the script printed. It is the ONE way the engine starts a login
// shell in a box, read or not (TestALoginShellIsStartedThroughLogin): a second one without
// the mark would be the one the next read takes.
func Login(script string) string {
	return "sh -lc " + Quote(LoginPath+`printf '\n%s\n' `+LoginReady+"\n"+script)
}

// LoginSaid is what [Login]'s script printed, of the shell's whole output, and false where
// the shell ended before the script began. A profile's EXIT trap may print after it, so an
// answer ends by a line of its own.
func LoginSaid(out string) (string, bool) {
	_, said, ready := strings.Cut(out, "\n"+LoginReady+"\n")
	return said, ready
}

// LoginAnswer is the output of a login shell under a silent profile whose script printed
// said: what a double of a box answers [Login] with.
func LoginAnswer(said string) string { return "\n" + LoginReady + "\n" + said }
