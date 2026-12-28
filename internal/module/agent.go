package module

import (
	"path"
	"slices"
	"strings"
)

// Agent is what every agent has of its own at the vendor: its settings and
// credential, and where that credential goes.
type Agent struct {
	Party

	// Access is nil for a module whose agents are on or off and no more.
	Access  *Access
	Box     Box
	Servers []Server

	// Leaves is what stays at the vendor of an agent that is turned off, where a
	// person made its account and so has to delete it: "Its robot stays at Expo
	// until you delete it there." Whoever turns one off reads it before.
	Leaves string

	// Revoke ends what an agent signed in with, at the vendor, when the agent is turned
	// off or gets another: a person pasted it, and nobody else would think of it. It goes
	// out with the very secrets it ends. Nil for a vendor that has no such request.
	Revoke *Request
}

// RetiredField is what an agent signed in with before, until the vendor has ended it: a
// name no setting of an agent's has where there is a [Agent.Revoke].
const RetiredField = "retired"

// Revokes reports whether the file says how what an agent signs in with is ended.
func (d *Definition) Revokes() bool { return d.Agent != nil && d.Agent.Revoke != nil }

// Box is what an agent's box gets, and only this agent's: a secret of the
// company's never enters one (ADR-0102).
//
// THE FILES STAND IN A FOLDER OF THE MODULE'S OWN, and a variable says where
// (`{box.folder}`): one that could name any path would write a shell's startup
// file, another module's settings or the harness's.
//
// A VALUE IN A FILE WHOSE NAME ENDS IN .json IS ESCAPED as inside a JSON string, so
// a token or a name with a quote or a backslash in it leaves the file whole, and
// the file writes the quotes around its place. Every other file and every variable
// takes a value as it is.
type Box struct {
	Env   []Field
	Files []File

	// Git is nil for a module that signs an agent's git in nowhere.
	Git *Git
}

// Git is the host that git in an agent's box signs in to, and whom the agent's
// commits in its repositories are by.
//
// ONE HOST. Git asks for a sign-in at whatever address a repository, or a submodule
// of one, names, and only this one is answered with the agent's credential. Which
// program answers is the engine's to say, so no variable of git's is a module's
// ([boxOwnPrefixes]).
type Git struct {
	// Host is written as one of [Definition.Hosts] is, and need not be one of them:
	// it is the box that asks there, and no request of the module's.
	Host Template

	// User and Password are what the host is answered with, Password a secret of the
	// agent's. Where one of the three has no value, git signs in nowhere.
	User, Password Template

	// Name and Email are both or neither. With neither, or where one has no value, a
	// commit is by the agent as its company names it.
	Name, Email Template
}

// boxFolder is the place that holds the folder's absolute path.
const boxFolder = "box.folder"

// File is one file in the module's folder.
type File struct {
	Path    string
	Content Template
}

// Server is the vendor's own MCP server, called as the agent.
type Server struct {
	Name string
	URL  Template
	As   string

	// Meta is added to the `_meta` of each message a client sends, where it has none of that
	// name: some servers read there what every call is about.
	Meta []Field

	// Only is the answer under which agents have it, to the setting in this place
	// (`company.url`), and nil where they always do: a vendor may run it for its own
	// cloud alone, and a company's own installation has none.
	Only *Only
}

const (
	maxBox = 24

	// maxServers has room for a vendor that runs one for each of its services: Google Cloud
	// has eight that agents work with.
	maxServers  = 12
	maxFileBody = 8000
)

func (a at) agent() *Agent {
	var g Agent
	known := a.partyKeys(&g.Party, agentHalf)
	known["access"] = func(v at) { v.r.access = v; g.Access = v.access() }
	known["box"] = func(v at) { g.Box = v.box() }
	known["servers"] = func(v at) {
		v.named(maxServers, func(name string, v at) { g.Servers = append(g.Servers, v.server(name)) })
	}
	known["leaves"] = func(v at) {
		g.Leaves = v.phrase(maxHint)
		a.r.leaves = v
	}
	known["revoke"] = func(v at) {
		g.Revoke, a.r.revoke = &Request{}, v
		v.object(v.requestKeys(g.Revoke, spot{half: agentHalf}))
		v.request(g.Revoke, agentHalf)
	}
	a.object(known)
	if g.Leaves != "" && g.Access != nil && g.Access.By == ByProgram {
		a.r.leaves.fail("is for an account that a person made, and the program makes them here: say it as a note of access.changes")
	}
	return &g
}

func (a at) box() Box {
	var b Box
	s := spot{half: agentHalf, secrets: true, boxed: true, alone: true, own: []string{boxFolder}}
	a.object(keys{
		"env": func(v at) {
			pairs := v.pairs()
			if len(pairs) > maxBox {
				v.fail("has %d entries, and %d is the most", len(pairs), maxBox)
				return
			}
			for _, p := range pairs {
				if why := refusedVariable(p.key); why != "" {
					p.name.fail("%s", why)
					continue
				}
				b.Env = append(b.Env, Field{Name: p.key, Value: p.value.template(maxText, s)})
			}
		},
		"files": func(v at) {
			pairs := v.pairs()
			if len(pairs) > maxBox {
				v.fail("has %d entries, and %d is the most", len(pairs), maxBox)
				return
			}
			for _, p := range pairs {
				if p.key == "" || path.IsAbs(p.key) || path.Clean(p.key) != p.key || strings.HasPrefix(p.key, "..") || strings.ContainsAny(p.key, "\\\x00\n") {
					p.name.fail("must be a plain path inside the module's own folder, such as config.json")
					continue
				}
				content := p.value.template(maxFileBody, s)
				if slices.Contains(content.Places(), boxFolder) {
					p.value.fail("names {%s}, which only a variable can: a file names its neighbour by a relative path", boxFolder)
				}
				b.Files = append(b.Files, File{Path: p.key, Content: content})
			}
		},
		"git": func(v at) { b.Git = v.git() },
	})
	if len(b.Files) > 0 && !slices.ContainsFunc(b.Env, func(f Field) bool { return slices.Contains(f.Value.Places(), boxFolder) }) {
		a.fail("has files, and no variable that says where: they stand in {%s}", boxFolder)
	}
	return b
}

func (a at) git() *Git {
	var g Git
	line := func(into *Template, s spot) func(at) {
		s.half, s.alone = agentHalf, true
		return func(v at) {
			*into = v.template(maxText, s)
			if strings.Contains(into.String(), "\n") {
				v.fail("must be one line")
			}
		}
	}
	password := line(&g.Password, spot{secrets: true, boxed: true})
	a.object(keys{
		"host":     func(v at) { g.Host = v.host() },
		"user":     line(&g.User, spot{}),
		"password": func(v at) { password(v); a.r.password = v },
		"name":     line(&g.Name, spot{}),
		"email":    line(&g.Email, spot{}),
	}, "host", "user", "password")
	if g.Name.IsZero() != g.Email.IsZero() {
		a.fail("has one of name and email, and a commit is by both: say both, or leave both out for the agent's own")
	}
	return &g
}

// refusedVariable says why a box takes no variable by this name, and is empty
// for one it does.
func refusedVariable(name string) string {
	upper := func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' }
	switch {
	case name == "" || strings.ContainsFunc(name, upper) || name[0] >= '0' && name[0] <= '9':
		return "must be named in capitals, digits and underscores"
	case slices.Contains(boxOwn, name), slices.ContainsFunc(boxOwnPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }):
		return "is a variable the box itself runs on"
	}
	return ""
}

// boxOwn are the variables that decide what a box runs, whom it trusts and
// where its traffic goes. A module that set one would change every other
// program there.
var boxOwn = []string{
	"PATH", "HOME", "USER", "SHELL", "IFS", "ENV", "BASH_ENV", "PWD", "TMPDIR", "XDG_CONFIG_HOME",
	"EDITOR", "VISUAL", "PAGER", "PROMPT_COMMAND",
	"NODE_OPTIONS", "NODE_PATH", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB", "JAVA_TOOL_OPTIONS",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS",
}

// boxOwnPrefixes begin the names of a family of them: the engine's own, the
// loader's, and git's, which can name a program for most of what git does.
var boxOwnPrefixes = []string{"CREWLET_", "LD_", "DYLD_", "GIT_"}

func (a at) server(name string) Server {
	srv := Server{Name: name, As: agentHalf.String()}
	a.object(keys{
		"url":  func(v at) { srv.URL = v.address(spot{half: agentHalf, optional: true}) },
		"as":   func(v at) { srv.As = v.phrase(MaxName) },
		"meta": func(v at) { srv.Meta = v.fields(spot{half: agentHalf}) },
		"only": func(v at) {
			if srv.Only = v.only(); srv.Only != nil {
				v.r.served = append(v.r.served, served{at: v, only: srv.Only})
			}
		},
	}, "url")
	a.r.outgoing = append(a.r.outgoing, outgoing{at: a, half: agentHalf, as: srv.As, host: hostOf(srv.URL)})
	return srv
}
