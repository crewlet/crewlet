package connection

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// BoxFolder is where the files of an agent's connections stand in its box, under
// its home, each connection's in a folder of its own: beside what else the engine
// keeps there, so whatever clears or leaves out `.crewlet` does so with these.
const BoxFolder = ".crewlet/apps"

func (c *Connection) boxFolder() string { return BoxFolder + "/" + c.Name }

// gitFolder is where the file stands that each connection's git signs in with, by the
// connection's name. No connection is called that, whose name has no hyphen.
const gitFolder = BoxFolder + "/git-sign-in"

// BoxDefaults is what the module's `agent.box` puts in the box of an agent that
// is on ([seataccess.BoxDefaulter]): each value the agent's own, and filled at
// launch. ONE THAT WORKS AS THE COMPANY gets none of what names something of its own: that is of
// an account which is turned off, and a box is given no secret of the company's (ADR-0102).
func (v vendor) BoxDefaults(_ *config.Company, role *config.Role) seataccess.BoxSet {
	var set seataccess.BoxSet
	if v.Module.Agent == nil || role == nil {
		return set
	}
	shares := role.Integrations.Connections[v.Name].WorksAsCompany(v.Module)
	without := func(t module.Template) bool { return shares && slices.ContainsFunc(t.Places(), v.Module.OfAgent) }
	value := func(t module.Template, escape func(string) string) *boxValue {
		return &boxValue{of: v.Connection, agent: role.IdentityKey(), text: t, escape: escape}
	}
	for _, env := range v.Module.Agent.Box.Env {
		if without(env.Value) {
			continue
		}
		of, into := value(env.Value, nil), &set.Env
		if of.Secret() {
			into = &set.Credentials
		}
		if *into == nil {
			*into = map[string]seataccess.BoxValue{}
		}
		(*into)[env.Name] = of
	}
	for _, file := range v.Module.Agent.Box.Files {
		if without(file.Content) {
			continue
		}
		var escape func(string) string
		if strings.HasSuffix(file.Path, ".json") {
			escape = inJSON
		}
		content := value(file.Content, escape)
		set.Files = append(set.Files, seataccess.BoxFile{
			Path: v.boxFolder() + "/" + file.Path, Content: content, Rewritten: len(content.issued()) > 0,
		})
	}
	if git := v.Module.Agent.Box.Git; git != nil && !slices.ContainsFunc([]module.Template{git.Host, git.User, git.Password, git.Name, git.Email}, without) {
		host := seataccess.GitHost{Address: boxAddress{value(git.Host, nil)}}
		if !git.Name.IsZero() {
			host.Name, host.Email = value(git.Name, nil), value(git.Email, nil)
		}
		password := value(git.Password, nil)
		file := seataccess.GitSignIn(gitFolder+"/"+v.Name, host, value(git.User, nil), password)
		file.Rewritten = len(password.issued()) > 0
		set.Files = append(set.Files, file)
	}
	return set
}

// inJSON is a value as it stands inside a JSON string: a name with a quote in it
// would else end the string, and the tool could not read its own settings.
func inJSON(s string) string {
	quoted, err := json.Marshal(s)
	if err != nil {
		return s
	}
	return string(quoted[1 : len(quoted)-1])
}

// boxValue is one variable or file of an agent's box, as the module wrote it.
type boxValue struct {
	of     *Connection
	agent  string
	text   module.Template
	escape func(string) string // nil for a value that goes in as it is
}

// home stands for the box's home while a value is filled. No variable can hold
// it, so what is filled in never does.
const home = "\x00"

// Secret implements [seataccess.BoxValue].
func (b *boxValue) Secret() bool { return slices.ContainsFunc(b.text.Places(), b.of.Module.Secret) }

// issued is the variable of each credential in it that the vendor issues, which ends
// while the box may still run.
func (b *boxValue) issued() []string {
	var out []string
	for _, place := range b.text.Places() {
		if i, _, _ := b.of.Module.Issued(place); i != nil {
			out = append(out, b.of.sealedAs(place, b.agent))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// String implements [seataccess.BoxValue]: each secret by the name it is sealed
// under, with the part of it that stands there, and the folder from the box's home.
func (b *boxValue) String() string {
	named := func(name string) (string, bool) { return "${" + name + "}", true }
	text, there, err := b.fill(func(place string) (string, bool, error) {
		if i, _, part := b.of.Module.Issued(place); i != nil && part != "" {
			return "${" + b.of.sealedAs(place, b.agent) + "}." + part, true, nil
		}
		return b.of.Text(named, b.agent, place)
	}, nil)
	if err != nil || !there {
		return b.text.String()
	}
	return strings.ReplaceAll(text, home, "~")
}

// Fill implements [seataccess.BoxValue].
//
// AN AGENT THAT IS NOT SET UP YET GETS NOTHING OF THE CONNECTION, not the half it
// has: a tool that finds one of two values fails in words that name neither.
//
// A CREDENTIAL THE VENDOR ISSUES IS READ FOR THE VALUE IT STANDS IN and no other, since
// reading it asks the vendor: a box is given none that nothing in it uses.
func (b *boxValue) Fill(read func(name string) (string, bool)) seataccess.BoxFill {
	left := b.left(read)
	var unissued []string
	for _, name := range b.issued() {
		if v, _ := read(name); v == "" {
			unissued = append(unissued, name)
		}
	}
	if left != "" {
		return seataccess.BoxFill{Left: left}
	}
	if len(unissued) > 0 {
		return seataccess.BoxFill{Missing: unissued}
	}
	var secrets []string
	text, there, err := b.fill(func(place string) (string, bool, error) {
		return b.of.Text(read, b.agent, place)
	}, &secrets)
	if missing, ok := errors.AsType[*module.Missing](err); ok && b.of.Module.Secret(missing.Place) {
		return seataccess.BoxFill{Missing: []string{b.of.sealedAs(missing.Place, b.agent)}}
	}
	switch {
	case err != nil:
		return seataccess.BoxFill{Left: err.Error()}
	case !there:
		return seataccess.BoxFill{}
	}
	return seataccess.BoxFill{Text: strings.Split(text, home), Secrets: secrets}
}

// left is why an agent gets nothing of the connection yet, and empty for one that is
// set up. It asks read for every variable that a value of the connection's may need.
func (b *boxValue) left(read Lookup) string {
	for _, name := range b.of.boxReads(b.agent) {
		read(name)
	}
	return b.of.ToFillIn(b.agent, read)
}

// boxAddress is a host as the address that something in a box asks.
type boxAddress struct{ *boxValue }

// Fill implements [seataccess.BoxValue]. A host whose setting nobody filled in is none.
func (b boxAddress) Fill(read func(name string) (string, bool)) seataccess.BoxFill {
	if left := b.left(read); left != "" {
		return seataccess.BoxFill{Left: left}
	}
	address, _, err := b.text.Base(func(place string) (any, bool, error) { return b.of.Text(read, b.agent, place) })
	if _, unanswered := errors.AsType[*module.Missing](err); unanswered {
		return seataccess.BoxFill{}
	}
	if err != nil {
		return seataccess.BoxFill{Left: err.Error()}
	}
	return seataccess.BoxFill{Text: []string{address}}
}

// fill is the value with text in its places, and false for one that is a single
// place with nothing in it. Each secret in it is added to secrets.
func (b *boxValue) fill(
	text func(place string) (string, bool, error), secrets *[]string,
) (string, bool, error) {
	return b.text.Text(func(place string) (any, bool, error) {
		if place == "box.folder" {
			return home + "/" + b.of.boxFolder(), true, nil
		}
		secret := b.of.Module.Secret(place)
		if secret && !strings.HasPrefix(place, "agent.") {
			// ADR-0102. The definition's reader refuses it, and a box must not
			// depend on that.
			return nil, false, fmt.Errorf("{%s} is the company's secret, and none enters an agent's box", place)
		}
		in, there, err := text(place)
		if err != nil {
			return nil, false, err
		}
		if secret && !there {
			return nil, false, &module.Missing{Place: place}
		}
		if strings.Contains(in, home) {
			return nil, false, fmt.Errorf("{%s} holds a character no variable can", place)
		}
		if secret && secrets != nil {
			*secrets = append(*secrets, in)
		}
		if b.escape != nil {
			in = b.escape(in)
		}
		return in, there, nil
	})
}

// sealedAs is the name a secret's place is sealed under for agent. A place that names a
// part of a credential is of the credential, which has the one name.
func (c *Connection) sealedAs(place, agent string) string {
	_, name, _ := strings.Cut(place, ".")
	name, _, _ = strings.Cut(name, ".")
	return c.SecretName(name, agent)
}

// boxReads is every variable a value in the agent's box may need: what is sealed
// for the agent, and what its answers and the company's name, less the answer to
// a secret of the company's.
func (c *Connection) boxReads(agent string) []string {
	var out []string
	for _, field := range (vendor{c}).sealedFields() {
		out = append(out, c.SecretName(field, agent))
	}
	named := func(p *module.Party, answers map[string]any) {
		for _, s := range p.Settings {
			if s.Kind != module.SettingSecret {
				out = append(out, names(answers[s.Name])...)
			}
		}
	}
	named(&c.Module.Company, c.answers)
	named(vendor{c}.forAgents(), c.agents()[agent].answers)
	slices.Sort(out)
	return slices.Compact(out)
}

// names is each variable an answer names.
func names(answer any) []string {
	switch v := answer.(type) {
	case string:
		return envref.Names(v)
	case []any:
		var out []string
		for _, item := range v {
			out = append(out, names(item)...)
		}
		return out
	}
	return nil
}
