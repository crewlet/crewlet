package engine

import (
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
)

// THE COMPANY'S CODE HOSTS ARE ITS CONNECTIONS' TO THOSE, from the revision that makes one
// until the one that takes it away, whose code there is this company's with it. A module
// that hosts no code is none of them, and one without a webhook is one all the same.
func TestTheCodeHostsAreTheRevisions(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	new(standInHost).on(e)
	webhook, jobs := strings.Index(moduletest.Forge, "\nwebhook:\n"), strings.Index(moduletest.Forge, "\njobs:\n")
	if webhook < 0 || jobs < webhook {
		t.Fatal("the forge's definition has no webhook before its jobs")
	}
	silent := strings.Replace(moduletest.Forge[:webhook]+moduletest.Forge[jobs:], "  keeps:\n    hook_token: {secret: true, make: token}\n", "", 1)
	revision := func(definition, integrations string) *Company {
		t.Helper()
		cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "forge") + integrations))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
			t.Fatal(err)
		}
		company, err := NewCompanyWith(cfg, e.resolver())
		if err != nil {
			t.Fatal(err)
		}
		return company
	}
	of := func(name, group string) string { return name + ": {module: forge, settings: {group: " + group + "}}" }
	e.epoch.current.Store(revision(moduletest.Forge, "integrations: {"+of("forge", "acme")+"}\n"))
	routing(t, e)
	for _, c := range []struct {
		when, integrations, definition string
		reads                          map[string]string // a repository, and the connection it is read at
	}{
		{"at first", "", "", map[string]string{"acme/web": "forge", "acme-labs/web": ""}},
		{"with a second one", "integrations: {" + of("forge", "acme") + ", " + of("forge_labs", "acme-labs") + "}\n", moduletest.Forge,
			map[string]string{"acme/web": "forge", "acme-labs/web": "forge_labs"}},
		{"with the first gone, and the other's owner another", "integrations: {" + of("forge_labs", "acme-tools") + "}\n", moduletest.Forge,
			map[string]string{"acme/web": "", "acme-labs/web": "", "acme-tools/web": "forge_labs"}},
		{"for one without a webhook", "integrations: {" + of("forge", "acme") + "}\n", silent, map[string]string{"acme/web": "forge"}},
		{"with none", "", moduletest.Forge, map[string]string{"acme/web": ""}},
	} {
		if c.definition != "" {
			e.reconcileModules(t.Context(), revision(c.definition, c.integrations))
		}
		for path, connection := range c.reads {
			got, ok := e.codeHosts.Repository("https://forge.example.com/" + path)
			if ok != (connection != "") || got.Host.Connection != connection {
				t.Errorf("%s, %s is read at %q (%v), want %q", c.when, path, got.Host.Connection, ok, connection)
			}
		}
	}
	if e.codeHosts.Any() {
		t.Error("a company without a connection has a code host")
	}
	e.reconcileModules(t.Context(), revised(t, e, "integrations: {desk: {}}\n", moduletest.Desk))
	if e.codeHosts.Any() {
		t.Error("a support desk is a code host")
	}
}

// LINKS TO A MODULE'S APP ARE DRAWN AS ITS FILE SAYS, with the answers of each connection and
// the logo of the very package the settings name. A connection whose addresses wait for an
// answer has no links yet, and a logo that can't be read costs the others nothing.
func TestLinksToAModulesAppAreDrawnAsItSays(t *testing.T) {
	t.Parallel()
	// Each group has a server of its own here, so that an address waits for an answer.
	definition := strings.NewReplacer("https://forge.example.com/", "https://{company.group}.forge.example.com/",
		"{kind: text, label: Group}", `{kind: text, label: Group, shape: {pattern: "[a-z-]+", says: small letters}}`,
	).Replace(moduletest.Forge)
	archive, err := pack.Write(pack.Files{Definition: []byte(definition), Program: []byte("\x00asm\x01\x00\x00\x00 and its sections"),
		Logo: []byte("<svg/>"), Readme: []byte("# Forge\n"), Licence: []byte("MIT\n")})
	if err != nil {
		t.Fatal(err)
	}
	node := func() *modulekeep.Packages {
		return &modulekeep.Packages{Dir: filepath.Join(t.TempDir(), "modules"), Log: slog.New(slog.DiscardHandler)}
	}
	e := connectedEngine(t, "")
	e.modules = node()
	digest, _, _, err := e.modules.Add(archive)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n  forge: {version: 1.0.0, digest: \"" + digest + "\"}\n" +
		"integrations: {forge: {settings: {group: acme}}, forge_labs: {module: forge, settings: {group: acme-labs}}, forge_new: {module: forge}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), e.modules); err != nil {
		t.Fatal(err)
	}
	company, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	e.epoch.current.Store(company)

	of := func(group, logo string) ModuleLinks {
		at := "https://" + group + ".forge.example.com"
		return ModuleLinks{Title: "Acme Forge", Logo: logo, Owners: []string{group}, Base: at, Forms: []module.Form{
			{Address: at + "/{repository}/issues/{number}", Shown: "{repository}#{number}"},
			{Address: at + "/{repository}/changes/{number}", Shown: "{repository}!{number}"},
			{Address: at + "/{repository}/commits/{commit}", Shown: "{repository}@{commit}"},
			{Address: at + "/{repository}", Shown: "{repository}"},
		}}
	}
	if got, want := e.ModuleLinks(t.Context()), []ModuleLinks{of("acme", "<svg/>"), of("acme-labs", "<svg/>")}; !reflect.DeepEqual(got, want) {
		t.Errorf("links are drawn as\n%q\nwant\n%q", got, want)
	}
	e.modules = node()
	if got, want := e.ModuleLinks(t.Context()), []ModuleLinks{of("acme", ""), of("acme-labs", "")}; !reflect.DeepEqual(got, want) {
		t.Errorf("without the package, links are drawn as\n%q\nwant\n%q", got, want)
	}
}
