package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// withForge is a revision of e's company that has the made-up forge installed, its package
// holding definition.
func withForge(t *testing.T, e *Engine, integrations, definition string) *Company {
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

// EVERY CONNECTION IS A SOURCE OF THE ATLAS, and a code host hands its files over too. One
// whose module has nothing for it is a source that is off: a connection with none is taken
// for one this node could not read, and all that its files declared would stay.
func TestEveryConnectionIsASourceOfTheAtlas(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	new(standInHost).on(e)
	nothing, _, _ := strings.Cut(strings.Replace(moduletest.Forge, "    files: true\n", "", 1), "\natlas:\n")
	for _, c := range []struct {
		definition string
		hosts, on  bool
	}{{moduletest.Forge, true, true}, {nothing, false, false}} {
		company := withForge(t, e, "integrations: {forge: {settings: {group: acme}}}\n", c.definition)
		e.epoch.current.Store(company)
		sources := e.connectionSources()
		if len(sources) != 1 || sources[0].Kind() != "forge" {
			t.Fatalf("the connections are the sources %v", sources)
		}
		_, hosts := sources[0].(collect.CodeHost)
		if on := collect.Connected(sources[0], company.Config); hosts != c.hosts || on != c.on {
			t.Errorf("it hands files over: %v, and is read: %v, want %v and %v", hosts, on, c.hosts, c.on)
		}
	}
}

// A PROGRAM THAT LOOKS AS THE AGENTS IS TOLD WHO IS ON THERE NOW, however long the same one
// has been asked: a revision that turns an agent off, and an account that this node reads
// later, both count at the next question. With nobody on there is nothing to read with.
func TestAProgramThatLooksAsTheAgentsIsToldWhoIsOnNow(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.notify.accounts = notify.Accounts{} // read, and nobody has one
	var told []string
	(&standInHost{Program: asktest.Program{"atlas": func(_ context.Context, q asktest.Question) (any, error) {
		var asked struct{ Agents []struct{ Handle string } }
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		for _, a := range asked.Agents {
			told = append(told, a.Handle)
		}
		return map[string]any{"entries": []any{}}, nil
	}}}).on(e)
	definition := strings.Replace(moduletest.Forge, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n", 1)
	company := func(ada, bo bool) string {
		return fmt.Sprintf("integrations: {forge: {settings: {group: acme}}}\nroles: [{name: Ada, handle: ada, integrations: {forge: {enabled: %t}}}, "+
			"{name: Bo, handle: bo, integrations: {forge: {enabled: %t}}}]\n", ada, bo)
	}
	for _, c := range []struct {
		when     string
		ada, bo  bool
		accounts map[string]notify.Account
		told     string
		nothing  bool
	}{
		{"with one account", true, true, map[string]notify.Account{"ada": {IDs: []string{"U-1"}, On: true}}, "ada", false},
		{"with both", true, true, map[string]notify.Account{"ada": {IDs: []string{"U-1"}, On: true}, "bo": {IDs: []string{"U-2"}, On: true}}, "ada bo", false},
		{"with one of them off", false, true, map[string]notify.Account{"ada": {IDs: []string{"U-1"}, On: true}, "bo": {IDs: []string{"U-2"}, On: true}}, "bo", false},
		{"with one of them not on there", true, true, map[string]notify.Account{"ada": {IDs: []string{"U-1"}}, "bo": {IDs: []string{"U-2"}, On: true}}, "bo", false},
		{"with both off", false, false, map[string]notify.Account{"ada": {IDs: []string{"U-1"}, On: true}, "bo": {IDs: []string{"U-2"}, On: true}}, "", true},
	} {
		e.epoch.current.Store(withForge(t, e, company(c.ada, c.bo), definition))
		e.notify.accounts = notify.Accounts{"forge": c.accounts}
		e.refreshParties(t.Context(), e.Company())
		told = nil
		_, err := e.connectionSources()[0].Collect(t.Context(), collect.Input{Config: e.Company().Config, Now: time.Now().UTC()})
		if got := strings.Join(told, " "); got != c.told || errors.Is(err, integration.ErrNotConfigured) != c.nothing || !c.nothing && err != nil {
			t.Errorf("%s the program is told of %q (%v), want %q", c.when, got, err, c.told)
		}
	}
}

// AN APP BEING DISCONNECTED IS NOT READ FOR THE ATLAS, from the press on, a read under
// way included: a vendor that is away would be waited for part by part.
//
// Mutation: ask whether it stays once, as the source is made, and the second part is asked.
func TestAnAppBeingDisconnectedIsNotReadForTheAtlas(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	store, err := e.IntegrationStore()
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	(&standInHost{Program: asktest.Program{"atlas": func(ctx context.Context, _ asktest.Question) (any, error) {
		// The press, while the first part is being read.
		asked++
		return map[string]any{"entries": []any{}}, store.SaveIntegration(ctx, integration.State{Kind: "forge", Disconnecting: true})
	}}}).on(e)
	definition := strings.Replace(moduletest.Forge, "      holds: [{kind: repository}]\n",
		"      holds: [{kind: repository}]\n    teams: {by: program, label: Teams, needs: Read teams, holds: [{kind: service}]}\n", 1)
	e.epoch.current.Store(withForge(t, e, "integrations: {forge: {settings: {group: acme}}}\n", definition))
	source := e.connectionSources()[0]
	for _, when := range []string{"while it is read", "from then on"} {
		_, err = source.Collect(t.Context(), collect.Input{Config: e.Company().Config, Now: time.Now().UTC()})
		if !errors.Is(err, collect.ErrLeaving) || asked != 1 {
			t.Errorf("%s the read ends with %v after %d parts asked, want it left after the first", when, err, asked)
		}
	}
	code, err := source.(collect.CodeHost).OpenCode(t.Context(), collect.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := code.Repositories(t.Context()); !errors.Is(err, collect.ErrLeaving) {
		t.Errorf("its repositories are listed: %v", err)
	}
}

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
	of := func(name, group string) string { return name + ": {module: forge, settings: {group: " + group + "}}" }
	e.epoch.current.Store(withForge(t, e, "integrations: {"+of("forge", "acme")+"}\n", moduletest.Forge))
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.backends.Queue, e.mode = q, statelog.ModeNormal
	if err := e.startInbound(t.Context(), e.Company()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.stopNotifications(context.Background()) })
	for _, c := range []struct {
		when, integrations, definition string
		reads                          map[string]string // a repository, and the connection it is read at
	}{
		{"as the node starts", "", "", map[string]string{"acme/web": "forge", "acme-labs/web": ""}},
		{"with a second one", "integrations: {" + of("forge", "acme") + ", " + of("forge_labs", "acme-labs") + "}\n", moduletest.Forge,
			map[string]string{"acme/web": "forge", "acme-labs/web": "forge_labs"}},
		{"with the first gone, and the other's owner another", "integrations: {" + of("forge_labs", "acme-tools") + "}\n", moduletest.Forge,
			map[string]string{"acme/web": "", "acme-labs/web": "", "acme-tools/web": "forge_labs"}},
		{"for one without a webhook", "integrations: {" + of("forge", "acme") + "}\n", silent, map[string]string{"acme/web": "forge"}},
		{"with none", "", moduletest.Forge, map[string]string{"acme/web": ""}},
	} {
		if c.definition != "" {
			e.reconcileModules(t.Context(), withForge(t, e, c.integrations, c.definition))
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
			{Address: at + "/{repository}/changes/{number}", Shown: "{repository}!{number}", Change: true},
			{Address: at + "/{repository}/commits/{commit}", Shown: "{repository}@{commit}"},
			{Address: at + "/{repository}", Shown: "{repository}"},
		}}
	}
	if got, want := e.ModuleLinks(t.Context()), []ModuleLinks{of("acme", "<svg/>"), of("acme-labs", "<svg/>")}; !reflect.DeepEqual(got, want) {
		t.Errorf("links are drawn as\n%+v\nwant\n%+v", got, want)
	}
	// THE APP IS THERE ONCE, whichever of its connections has links.
	if got, want := e.ModuleApps(t.Context()), map[string]ModuleApp{"forge": {Title: "Acme Forge", Logo: "<svg/>"}}; !maps.Equal(got, want) {
		t.Errorf("the apps are %+v, want %+v", got, want)
	}
	e.modules = node()
	if got, want := e.ModuleApps(t.Context()), map[string]ModuleApp{"forge": {Title: "Acme Forge"}}; !maps.Equal(got, want) {
		t.Errorf("without the package, the apps are %+v, want %+v", got, want)
	}
	if got, want := e.ModuleLinks(t.Context()), []ModuleLinks{of("acme", ""), of("acme-labs", "")}; !reflect.DeepEqual(got, want) {
		t.Errorf("without the package, links are drawn as\n%+v\nwant\n%+v", got, want)
	}
}

// A MODULE'S PRODUCT IS AN APP OF ITS OWN, by its own title and beside the module, and an
// app needs no links to be known by its own.
func TestAProductIsAnAppByItsOwnTitle(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite +
		"integrations: {suite: {}, suite_ads: {base: suite}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	e := connectedEngine(t, "")
	e.modules = &modulekeep.Packages{Dir: filepath.Join(t.TempDir(), "modules"), Log: slog.New(slog.DiscardHandler)}
	company, err := NewCompanyWith(cfg, e.resolver())
	if err != nil {
		t.Fatal(err)
	}
	e.epoch.current.Store(company)
	if links := e.ModuleLinks(t.Context()); len(links) != 0 {
		t.Fatalf("the suite has the links %+v, and this test is of apps without any", links)
	}
	want := map[string]ModuleApp{"suite": {Title: "Acme Suite"}, "suite_ads": {Title: "Acme Ads"}}
	if got := e.ModuleApps(t.Context()); !maps.Equal(got, want) {
		t.Errorf("the apps are %+v, want %+v", got, want)
	}
}
