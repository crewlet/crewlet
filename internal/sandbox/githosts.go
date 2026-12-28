package sandbox

import (
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A BOX'S GIT ON A HOST THAT IS NOT GITLET, where an integration of the seat signs it
// in as the seat ([Given.GitHosts]): settings in the environment, as its git on Gitlet
// has them (boxgit.go), each for that host alone, so what the box's own configuration
// says of any other holds.

// GitHost is a host that git in a box signs in to as the box's seat.
type GitHost struct {
	// Address is what the host's repositories stand under: a scheme and a host, with
	// a port or a path where it has one, no slash at the end and no '=', which no
	// [GitConfigParametersVar] item can name in a key.
	Address string

	// SignIn is the file, relative to the box's home, that holds git's whole answer to
	// the host: a line `username=` and a line `password=` (gitcredentials(7)).
	SignIn string

	// Name and Email are whom commits in the host's repositories are by.
	Name, Email string
}

// split is the address in its parts: https, git.example.com:8443 and forge.
func (h GitHost) split() (scheme, host, path string) {
	scheme, rest, _ := strings.Cut(h.Address, "://")
	host, path, _ = strings.Cut(rest, "/")
	return scheme, host, path
}

// Said is the host as a person reads it: its address without the https:// that most
// have.
func (h GitHost) Said() string { return strings.TrimPrefix(h.Address, "https://") }

// gitHostsSaid is each of hosts as a person reads it, nil for none.
func gitHostsSaid(hosts []GitHost) []string {
	var said []string
	for _, h := range hosts {
		said = append(said, h.Said())
	}
	return said
}

// Identity is the file, relative to the box's home, that says whom commits in the
// host's repositories are by, and its content: git's own configuration, since git
// takes an identity for some repositories alone from nothing but a file.
func (h GitHost) Identity() (path, content string) {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return h.SignIn + ".gitconfig", "[user]\n\tname = \"" + quoted.Replace(h.Name) + "\"\n\temail = \"" + quoted.Replace(h.Email) + "\"\n"
}

// GitHostsBrief is what a run is told of hosts, "" for none ([SetupStep.Brief]).
func GitHostsBrief(hosts []GitHost) string {
	var lines []string
	for _, h := range hosts {
		lines = append(lines, "Git signs in to "+h.Said()+" by itself, as you, and asks for its ssh addresses over https. "+
			"Your commits in its repositories are by "+h.Name+" <"+h.Email+">. "+
			"Never put a credential into a repository's address, and leave git's identity there as it is.")
	}
	return strings.Join(lines, "\n")
}

// settings are h's [GitConfigParametersVar] items in a box whose home is home.
func (h GitHost) settings(home string) []string {
	home = strings.TrimSuffix(home, "/")
	scheme, host, path := h.split()
	// git compares a remote's address with these as text, and one is copied from a page
	// in lower case.
	host = strings.ToLower(host)
	rest := strings.TrimSuffix(host+"/"+path, "/") + "/"
	name := host
	if port := strings.LastIndexByte(host, ':'); port > strings.LastIndexByte(host, ']') {
		name = host[:port]
	}
	identity, _ := h.Identity()
	file := shellword.Quote(home + "/" + h.SignIn)
	none := shellword.Quote("Crewlet has no sign-in of yours for " + h.Said() + " at the moment")
	scope, under := "credential."+scheme+"://"+rest+".helper", "url."+scheme+"://"+rest+".insteadOf"
	items := []string{
		// Empty RESETS the helper list for this host: one that the box's own
		// configuration has is neither asked first nor told to save the answer.
		GitConfigParameter(scope, ""),
		// READ AT EACH ASK, so a credential renewed in the file counts at once, and
		// printed by a command that is handed the file's name alone. With nothing in it
		// git is told to stop: it would go on to whatever else the box answers by, as
		// another account or by a prompt nobody sees. `store` and `erase` do nothing.
		GitConfigParameter(scope, `!f() { test "$1" = get || return 0; test -s `+file+` && cat `+file+
			` && return; echo `+none+` >&2; echo quit=1; }; f`),
	}
	// ITS ssh ADDRESSES ARE ASKED OVER HTTPS, a submodule's too: a box has no key for
	// them, and the sign-in is one for https.
	scp, ssh := "git@"+name+":", "ssh://git@"+name+"/"
	items = append(items, GitConfigParameter(under, scp), GitConfigParameter(under, ssh))
	// THE IDENTITY WHERE A REMOTE IS THE HOST'S, by the address the repository's own
	// configuration has, which is the one before that rewrite. In a pattern ** crosses a
	// slash only between two, so one of scp's form is two patterns.
	for _, remote := range []string{scheme + "://" + rest + "**", scheme + "://*@" + rest + "**", scp + "*", scp + "*/**", ssh + "**"} {
		remote = strings.ReplaceAll(remote, "[", `\[`) // an IPv6 host's, which would open a set
		items = append(items, GitConfigParameter("includeIf.hasconfig:remote.*.url:"+remote+".path", home+"/"+identity))
	}
	return items
}

// gitHosts is the hosts a launch's git signs in to, and where their settings go.
type gitHosts struct {
	hosts []GitHost

	// gitlet is the engine's own items for Gitlet ([LaunchEnv.GitOwn]).
	gitlet string
}

// over is env with the hosts' settings in a box whose home is home, env itself where
// there is no host. AFTER THE RUN ENVIRONMENT'S OWN ITEMS, which they so outrank for
// their hosts. ONE THAT STANDS BELOW ANOTHER'S ADDRESS COMES AFTER IT, Gitlet last, since
// it may stand below any: the other's settings hold there too, and would else outrank it.
func (g gitHosts) over(env map[string]string, home string) map[string]string {
	if len(g.hosts) == 0 {
		return env
	}
	items := []string{strings.TrimSpace(strings.TrimSuffix(env[GitConfigParametersVar], g.gitlet))}
	deeper := slices.SortedStableFunc(slices.Values(g.hosts), func(a, b GitHost) int {
		_, _, above := a.split()
		_, _, below := b.split()
		return len(above) - len(below)
	})
	for _, h := range deeper {
		items = append(items, h.settings(home)...)
	}
	items = append(items, g.gitlet)
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	out[GitConfigParametersVar] = strings.Join(slices.DeleteFunc(items, func(item string) bool { return item == "" }), " ")
	return out
}
