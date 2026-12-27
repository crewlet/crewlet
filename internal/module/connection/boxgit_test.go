package connection_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// gitSignIn is the file an agent's git signs in at the desk with.
const gitSignIn = ".crewlet/apps/git-sign-in/desk"

// signing is the desk whose agents' git signs in as git says, and that asks for no more
// than git needs: a definition that does is refused.
func signing(t *testing.T, git string) string {
	t.Helper()
	access, forge := "", ""
	if strings.Contains(git, "{company.forge}") {
		forge = "    forge: {kind: url, label: Forge, optional: true}\n"
	}
	if strings.Contains(git, "{agent.access}") {
		access = `    access:
      secret: true
      issued: {post: "{company.url}/oauth", as: agent, value: access_token, lasts: 1h}
`
	}
	return desk(t, wasBoxed, "  box: {git: "+git+"}\n", "    hook: {secret: true, make: token}\n", access,
		"    backup: {kind: secret, label: Backup token, optional: true}\n", "",
		"    owner: {kind: email,", forge+"    owner: {kind: email,")
}

// An app's token that the vendor issues for an hour, as one forge takes it, and a token
// that a person pasted, as another does, at whatever address the company has it.
const (
	issuedGit = `{host: git.desk.example.com, user: x-access-token, password: "{agent.access}", name: "{agent.mailbox}[bot]", email: "{agent.handle}@bots.example.com"}`
	pastedGit = `{host: "{company.url}", user: oauth2, password: "{agent.token}"}`

	// forgeGit is at an address that a company may leave out.
	forgeGit = `{host: "{company.forge}", user: x-access-token, password: "{agent.access}"}`
)

// gitOf is the file that the git of the agent called handle signs in at the desk with.
func gitOf(t *testing.T, c *config.Company, handle string) *seataccess.BoxFile {
	t.Helper()
	var found *seataccess.BoxFile
	for _, d := range seataccess.BoxDefaults(c, handle) {
		if d.File != nil && d.File.Git != nil {
			if found != nil {
				t.Fatalf("%s's git signs in by %s and by %s", handle, found.Path, d.File.Path)
			}
			found = d.File
		}
	}
	if found == nil {
		t.Fatalf("%s's git signs in nowhere", handle)
	}
	return found
}

// AN AGENT'S GIT SIGNS IN AS THE AGENT, with what the vendor issues it or a person
// pasted, at the host the module names or at the company's own address of it. The file is
// git's whole answer, a credential to scrub, and kept while the box runs where the vendor
// issues it. Who commits is whom the module says, or the engine's to say.
func TestAnAgentsGitSignsInAsTheAgent(t *testing.T) {
	t.Parallel()
	sealed := variables{adasToken: "ada-token", adasAccess: "at-1", adasMail: "ada-app", "QUEUE": "q"}
	for name, tc := range map[string]struct {
		git, address, at      string
		holds, shown, who, by string
		secret                string
		rewritten             bool
	}{
		"issued": {git: issuedGit, address: "https://git.desk.example.com", at: "git.desk.example.com",
			holds: "username=x-access-token\npassword=at-1\n", shown: "username=x-access-token\npassword=${" + adasAccess + "}\n",
			who: "ada-app[bot]", by: "ada@bots.example.com", secret: "at-1", rewritten: true},
		"pasted": {git: pastedGit, address: "https://desk.example.com/forge", at: "desk.example.com/forge",
			holds: "username=oauth2\npassword=ada-token\n", shown: "username=oauth2\npassword=${" + adasToken + "}\n",
			secret: "ada-token"},
	} {
		c := company(t, signing(t, tc.git), strings.ReplaceAll(twoAgents, "https://desk.example.com", "https://desk.example.com/forge/"))
		file := gitOf(t, c, "ada")
		if file.Path != gitSignIn || file.Rewritten != tc.rewritten || !file.Content.Secret() {
			t.Errorf("%s: git signs in by %s, a credential: %v, kept while the box runs: %v; want %s, a credential, %v", name,
				file.Path, file.Content.Secret(), file.Rewritten, gitSignIn, tc.rewritten)
		}
		fill := file.Content.Fill(sealed.read)
		if fill.Whole() != tc.holds || !slices.Equal(fill.Secrets, []string{tc.secret}) || fill.Left != "" || len(fill.Missing) > 0 {
			t.Errorf("%s: the file is filled as %+v, want %q", name, fill, tc.holds)
		}
		if got := file.Git.Address.Fill(sealed.read).Whole(); got != tc.address || file.Git.Said() != tc.at {
			t.Errorf("%s: git signs in to %s, said as %q; want %s, %q", name, got, file.Git.Said(), tc.address, tc.at)
		}
		var who, by string
		if file.Git.Name != nil {
			who, by = file.Git.Name.Fill(sealed.read).Whole(), file.Git.Email.Fill(sealed.read).Whole()
		}
		if who != tc.who || by != tc.by {
			t.Errorf("%s: a commit is by %q <%s>, want %q <%s>", name, who, by, tc.who, tc.by)
		}
		want := []seataccess.BoxFileLine{{Path: gitSignIn, Value: tc.shown, Rewritten: tc.rewritten, Git: tc.at}}
		if box := seataccess.BoxOf(c, integration.Kind("desk"), seataccess.Lane("desk"), "ada"); box == nil || !slices.Equal(box.Files, want) {
			t.Errorf("%s: the Agents tab has %+v, want %+v", name, box, want)
		}
	}
}

// GIT IS GIVEN A WHOLE ANSWER OR NONE: what is not issued yet is missing by its name, an
// agent that is not set up is left without, and so is one whose answers would be read as
// something else, a second line or another host. A company that names no host has nothing
// to fill in for it.
func TestAnAgentsGitIsGivenAWholeAnswerOrNone(t *testing.T) {
	t.Parallel()
	good := variables{adasToken: "ada-token", adasAccess: "at-1", "QUEUE": "q", "AT": "https://desk.example.com"}
	with := func(name, value string) connection.Lookup {
		sealed := maps.Clone(good)
		sealed[name] = value
		return sealed.read
	}
	for name, tc := range map[string]struct {
		git     string
		read    connection.Lookup
		missing []string
		left    string
	}{
		"not issued yet":         {git: issuedGit, read: with(adasAccess, ""), missing: []string{adasAccess}},
		"not pasted yet":         {git: pastedGit, read: with(adasToken, ""), left: `Fill in its "Personal token"`},
		"no host, and no token":  {git: forgeGit, read: with(adasAccess, "")},
		"two lines":              {git: pastedGit, read: with(adasToken, "a\nquit=0"), left: "more than one line"},
		"an address with an =":   {git: pastedGit, read: with("AT", "https://desk.example.com/a=b"), left: "holds a = or a *"},
		"an address of any name": {git: pastedGit, read: with("AT", "https://*.example.com"), left: "holds a = or a *"},
	} {
		c := company(t, signing(t, tc.git), strings.ReplaceAll(twoAgents, "https://desk.example.com", "${AT}"))
		fill := gitOf(t, c, "ada").Content.Fill(tc.read)
		if len(fill.Text) > 0 || !slices.Equal(fill.Missing, tc.missing) || (fill.Left == "") != (tc.left == "") || !strings.Contains(fill.Left, tc.left) {
			t.Errorf("%s: the file is filled as %+v, want nothing, missing %q, left %q", name, fill, tc.missing, tc.left)
		}
	}
}

// TWO ACCOUNTS AT ONE HOST, ONE SIGN-IN: git asks for a host and not for an account, so
// the connection named like its module has it, and what the others would have signed in
// with is told. At two hosts each has its own.
func TestTheMainAccountHasAnAgentsGit(t *testing.T) {
	t.Parallel()
	const connections = `integrations:
  aaa: {module: desk, settings: {url: "https://aaa.example.com", key: k}}
  desk: {settings: {url: "https://desk.example.com", key: k}}
  bbb: {module: desk, settings: {url: "https://AAA.example.com/", key: k}}
roles:
  - {name: Ada, handle: ada, integrations: {aaa: {enabled: true}, desk: {enabled: true}, bbb: {enabled: true}}}
`
	for git, want := range map[string]struct{ by, told []string }{
		issuedGit: {by: []string{gitSignIn}, told: []string{"aaa after desk at git.desk.example.com", "bbb after desk at git.desk.example.com"}},
		pastedGit: {by: []string{".crewlet/apps/git-sign-in/aaa", gitSignIn}, told: []string{"bbb after aaa at AAA.example.com"}},
	} {
		c := company(t, signing(t, git), connections)
		var by, told []string
		for _, d := range seataccess.BoxDefaults(c, "ada") {
			if d.File != nil && d.File.Git != nil {
				by = append(by, d.File.Path)
			}
		}
		slices.Sort(by)
		for _, clash := range seataccess.BoxClashes(c, "ada") {
			told = append(told, string(clash.Kind)+" after "+string(clash.By)+" at "+clash.Git)
		}
		if !slices.Equal(by, want.by) || !slices.Equal(told, want.told) {
			t.Errorf("git signs in by %q, told %q; want %q, %q", by, told, want.by, want.told)
		}
	}
}
