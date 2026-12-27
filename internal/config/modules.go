package config

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// ErrModuleUnavailable reports a module whose package could not be read, or not
// kept for the company. A sentinel of its own because the document may be
// sound: it is the package that is missing.
var ErrModuleUnavailable = errors.New("module unavailable")

// ModuleUnavailable is why the module connected under name can't be had, at its
// place in the document.
func ModuleUnavailable(name string, why error) error {
	return fault(entry(field("modules"), name), ErrModuleUnavailable, "%v", why)
}

// MaxModules bounds `modules`. A company connects a few dozen apps, and every
// node reads each definition before it applies a revision.
const MaxModules = 100

// Module is one integration the company installed, under the name it is
// connected by.
//
// THE DIGEST IS WHAT RUNS. The source and the version say where the module came
// from and what its author calls it; the bytes are held to the digest wherever
// they are read from.
type Module struct {
	Source  string `yaml:"source,omitempty" json:"source,omitempty" js:"maxlen=320" desc:"The address the module was published to, without a version (ghcr.io/acme/crewlet-stripe). Absent for a module added as a file."`
	Version string `yaml:"version" json:"version" js:"required;maxlen=40" desc:"The module's version, as its author numbers it (2.1.0)."`
	Digest  string `yaml:"digest" json:"digest" js:"required" desc:"The SHA-256 of the module's package, as sha256: and 64 hex digits. Every node runs the package with this digest and no other."`
}

// The shapes of a module's version and digest. Its name is held to the rule
// its author's is ([module.IsName]).
var (
	moduleVersion = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[a-z0-9.-]+)?$`)
	})
	moduleDigest = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	})
)

// ModuleUnchecked warns that the module connected under name was not looked at:
// it was added as a file, which only the company's own nodes hold, or it was
// published and the caller fetches nothing.
func (c *Company) ModuleUnchecked(name string) Warning {
	path := entry(field("modules"), name)
	if c.Modules[name].Source != "" {
		return moduleNotFetched.a.raise(path, fmt.Sprintf("%s: the module's package was not fetched, so nothing it "+
			"is set to was checked here", path))
	}
	return moduleUnchecked.a.raise(path, fmt.Sprintf("%s: the module was added as a file, which only this company's "+
		"nodes hold, so nothing it is set to was checked here", path))
}

var (
	moduleUnchecked = saysElsewhere("Modules nobody checked here",
		"This module was added as a file, and only your company's own servers hold it, so its settings were not "+
			"checked. They are checked when you save.")
	moduleNotFetched = saysElsewhere("Modules left unchecked offline",
		"This module was not fetched, so its settings were not checked. They are checked when you save.")
)

// ModuleReader reads the definition of a module a company names.
type ModuleReader interface {
	Definition(ctx context.Context, name string, m Module) (*module.Definition, error)
}

// attachedModule is a definition this process read, and the package it is from.
type attachedModule struct {
	digest     string
	definition *module.Definition
}

// AttachModules reads the definition of every module the company names, so
// [Company.Validate] and [Company.ValidateRunnable] can judge what it does with
// them. Decoding reads nothing: whoever is about to judge, write or run a
// company says where its modules are read from.
//
// It reports every module that can't be read, each at its own key, and leaves
// one whose digest is none to the rules, which say so better. A nil reader
// reads none, and says nothing of it: the rules do.
func (c *Company) AttachModules(ctx context.Context, from ModuleReader) error {
	read := make(map[string]attachedModule, len(c.Modules))
	var p problems
	for _, name := range slices.Sorted(maps.Keys(c.Modules)) {
		m, path := c.Modules[name], entry(field("modules"), name)
		if from == nil || !moduleDigest().MatchString(m.Digest) {
			continue
		}
		d, err := from.Definition(ctx, name, m)
		switch {
		case err != nil:
			p.wrap(ModuleUnavailable(name, err))
		case d.Version != m.Version:
			p.add(at(path, "version"), ErrConflict,
				"the package with this digest is version %s, not %q; write its own version, or the digest of "+
					"the version you want", d.Version, m.Version)
		default:
			read[name] = attachedModule{digest: m.Digest, definition: d}
		}
	}
	c.attached = read
	return p.err()
}

// RunsPrograms reports whether a module of the company's brings a program, which each
// of its nodes runs.
func (c *Company) RunsPrograms() bool {
	for name := range c.Modules {
		if d, read := c.Module(name); read && d.Program != nil {
			return true
		}
	}
	return false
}

// JudgeModules attaches the company's modules and then holds it to rules,
// answering both: why a module could not be read, and every fault the rules
// find beside it.
func (c *Company) JudgeModules(ctx context.Context, from ModuleReader, rules func(*Company) error) error {
	unread := c.AttachModules(ctx, from)
	if unread == nil {
		return rules(c)
	}
	return errors.Join(unread, c.WithoutUnread(rules(c)))
}

// WithoutUnread is the rules' answer for a caller that can do without a module
// nobody read, or says itself why. Every other fault stands, one about the same
// module's name too.
func (c *Company) WithoutUnread(err error) error {
	unread := c.UnreadModules()
	return withoutFaults(err, func(at Path, kind string) bool {
		return kind == kindName(ErrModuleUnavailable) && holdsPath(unread, at)
	})
}

// UnreadModules is the place of every module whose definition this process has
// not read.
func (c *Company) UnreadModules() []Path {
	var out []Path
	for _, name := range slices.Sorted(maps.Keys(c.Modules)) {
		if _, read := c.Module(name); !read {
			out = append(out, entry(field("modules"), name))
		}
	}
	return out
}

// Module is the definition of the module connected under one name, and false
// where the company names none or its definition was not read.
func (c *Company) Module(connection string) (*module.Definition, bool) {
	if c == nil {
		return nil, false
	}
	m, named := c.Modules[connection]
	read, ok := c.attached[connection]
	// THE DIGEST AGAIN, so a document changed after its modules were read
	// never puts a new version's settings beside the old one's definition.
	if !named || !ok || read.digest != m.Digest {
		return nil, false
	}
	return read.definition, true
}

// validateModules holds each entry of `modules` to what a node can run: a
// digest that names a package, whose definition was read.
func (c *Company) validateModules() error {
	var p problems
	for _, name := range slices.Sorted(maps.Keys(c.Modules)) {
		m, path := c.Modules[name], entry(field("modules"), name)
		_, read := c.Module(name)
		switch {
		case m.Digest == "":
			p.add(at(path, "digest"), ErrMissing, "write the digest of the module's package: it says which "+
				"bytes every node runs")
		case !moduleDigest().MatchString(m.Digest):
			p.add(at(path, "digest"), ErrShape, "%q must be sha256: and 64 hex digits", m.Digest)
		case !read:
			p.add(path, ErrModuleUnavailable, "its package was not read, so nothing can say what the company does with it")
		}
	}
	return p.err()
}

// validateModuleNames holds each entry of `modules` to what a person may write.
//
// AN ADMISSION RULE: a node runs a module by its digest whatever it is called,
// and a later build that ships an integration of its own under a module's name
// must still run the company that connected the module first.
func (c *Company) validateModuleNames() error {
	var p problems
	if len(c.Modules) > MaxModules {
		p.add(field("modules"), ErrOutOfRange, "%d modules; the most is %d", len(c.Modules), MaxModules)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Modules)) {
		m, path := c.Modules[name], entry(field("modules"), name)
		switch {
		case !module.IsName(name):
			p.add(path, ErrShape, "%q must be small letters, digits and single underscores, beginning with a "+
				"letter, and at most %d characters", name, module.MaxName)
		case slices.Contains(integrationKeys(), name):
			p.add(path, ErrConflict, "%s is an integration of the engine's own, set up under integrations.%s; "+
				"connect the module under another name", name, name)
		case takenPages[name] != "":
			// ITS OWN CONNECTION would have the name, and that page is another's.
			p.add(path, ErrConflict, "%s; connect the module under another name", takenPages[name])
		}
		switch {
		case m.Version == "":
			p.add(at(path, "version"), ErrMissing, "write the module's version, such as 2.1.0")
		case !moduleVersion().MatchString(m.Version):
			p.add(at(path, "version"), ErrShape, "%q must be three numbers such as 2.1.0", m.Version)
		}
		if m.Source == "" {
			continue
		}
		switch r, err := registry.ParseReference(m.Source); {
		case err != nil:
			p.add(at(path, "source"), ErrShape, "%v", err)
		case r.Version != "":
			p.add(at(path, "source"), ErrShape, "%q holds a version; write the version under version, and the "+
				"address without it", m.Source)
		}
	}
	return p.err()
}

// integrationKeys is every key the engine itself defines under `integrations`.
var integrationKeys = sync.OnceValue(func() []string {
	t := reflect.TypeFor[Integrations]()
	var out []string
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
})
