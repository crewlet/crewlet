package config_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// lounging is a company that has the module lounge installed, which file defines, or which
// nobody read where that is empty. Its document says the rest.
func lounging(t *testing.T, file, rest string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "lounge") + rest))
	if err != nil {
		t.Fatal(err)
	}
	if file == "" {
		return c
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
		t.Fatal(err)
	}
	return c
}

// A CHAT IS NAMED AND NEVER FOUND, as a tracker is: a connected one reaches the company's agents,
// and where its rooms are and its people talk stays where it was until the company says so.
//
// Mutations: take a connection that is a chat for the company's; read one of the engine's own
// words for a connection; let what the company talks on be disconnected.
func TestAConnectionIsTheChatOnlyWhereTheCompanySaysSo(t *testing.T) {
	t.Parallel()
	const two = "integrations: {lounge: {}, team_talk: {module: lounge}}\n"
	for name, c := range map[string]struct {
		file, rest string
		backend    config.ChatBackend
		on         config.VendorApp
	}{
		"connected alone": {moduletest.Lounge, two, config.ChatChatlet, config.VendorApp{}},
		"named":           {moduletest.Lounge, two + "chat: {backend: lounge}\n", "lounge", config.VendorApp{Name: "lounge", Title: "Acme Lounge"}},
		"another one is": {moduletest.Lounge, two + "chat: {backend: team_talk}\n", "team_talk",
			config.VendorApp{Name: "team_talk", Title: "Acme Lounge (team_talk)"}},
		"beside Chatlet":            {moduletest.Lounge, two + "chat: {backend: chatlet}\n", config.ChatChatlet, config.VendorApp{}},
		"on none":                   {moduletest.Lounge, two + "chat: {backend: none}\n", config.ChatNone, config.VendorApp{}},
		"named, and nobody read it": {"", two + "chat: {backend: lounge}\n", "lounge", config.VendorApp{Name: "lounge", Title: "lounge"}},
		"nothing is anywhere":       {moduletest.Lounge, "", config.ChatChatlet, config.VendorApp{}},
	} {
		company := lounging(t, c.file, c.rest)
		if err := company.Validate(); c.file != "" && err != nil {
			t.Errorf("%s: it is refused: %v", name, err)
		}
		got, on := company.VendorChat()
		if company.ChatBackendFor() != c.backend || got != c.on || on != (c.on != config.VendorApp{}) {
			t.Errorf("%s: the company is on %q, and that is %+v (%v); want %q, %+v", name, company.ChatBackendFor(), got, on, c.backend, c.on)
		}
		for _, connection := range []string{"lounge", "team_talk"} {
			var holds []config.Use
			if connection == c.on.Name {
				holds = []config.Use{{As: "chat", Setting: "chat.backend"}}
			}
			if got := company.UsesOf(connection); !slices.Equal(got, holds) {
				t.Errorf("%s: %s is used as %q, want %q", name, connection, got, holds)
			}
		}
	}
}

// A JOB GIVEN TO AN APP AT WHICH NO AGENT IS ON is done by nobody, and is said before it is saved:
// of the chat, the tasks and the pages alike, and of a second connection by its own name.
//
// Mutations: count a person who is on; look at the app whatever it is used for; look at another
// connection to the same module; say it of a company that has no agent to turn on.
func TestAJobAtAnAppWhereNoAgentIsOnIsWarnedOf(t *testing.T) {
	t.Parallel()
	const (
		two    = "integrations: {lounge: {}, team_talk: {module: lounge}}\n"
		on     = two + "chat: {backend: lounge}\n"
		agents = "roles:\n  - {name: CEO, handle: ceo%s}\n  - {name: Founder, handle: founder, kind: human}\n"
	)
	with := func(ceo string) string { return strings.Replace(agents, "%s", ceo, 1) }
	for name, c := range map[string]struct{ file, rest, at, says, item string }{
		"the chat":            {moduletest.Lounge, on + with(""), "chat.backend", "the company talks on Acme Lounge, ", "Acme Lounge"},
		"turned off":          {moduletest.Lounge, on + with(", integrations: {lounge: {enabled: false}}"), "chat.backend", "nobody answers", "Acme Lounge"},
		"on at the other one": {moduletest.Lounge, on + with(", integrations: {team_talk: {enabled: true}}"), "chat.backend", "`integrations.lounge`", "Acme Lounge"},
		"on":                  {moduletest.Lounge, on + with(", integrations: {lounge: {enabled: true}}"), "", "", ""},
		"no job of the app's": {moduletest.Lounge, two + with(""), "", "", ""},
		"people alone":        {moduletest.Lounge, on + "roles:\n  - {name: Founder, handle: founder, kind: human}\n", "", "", ""},
		"nobody read it":      {"", on + with(""), "chat.backend", "the company talks on lounge, ", "lounge"},
		"the tasks":           {moduletest.Backlog(), "integrations: {lounge: {}}\ntracker: {backend: lounge}\n" + with(""), "tracker.backend", "no agent takes one up", "Acme Desk"},
		"the pages":           {moduletest.Shelf, "integrations: {lounge: {}}\nknowledge: {backend: lounge}\n" + with(""), "knowledge.backend", "no agent reads or writes one", "Acme Shelf"},
	} {
		var said []config.Warning
		for _, w := range lounging(t, c.file, c.rest).Warnings() {
			if strings.HasSuffix(w.Path, ".backend") {
				said = append(said, w)
			}
		}
		if c.at == "" {
			if len(said) != 0 {
				t.Errorf("%s: it is warned of %+v", name, said)
			}
			continue
		}
		if len(said) != 1 || said[0].Path != c.at || said[0].Item != c.item || said[0].Kind != config.WarningAdvisory || !strings.Contains(said[0].Message, c.says) {
			t.Errorf("%s: it is warned of %+v; want one at %s about %s that says %q", name, said, c.at, c.item, c.says)
		}
	}
}

// WHAT IS NAMED IS A CHAT, as what a tracker names keeps work, and a connection can't take one
// of the setting's own words for its name.
//
// Mutations: take any connection; refuse one nobody read; leave Chatlet's name free.
func TestAChatThatIsNoneIsRefused(t *testing.T) {
	t.Parallel()
	const own = `Write "chatlet" or "none"`
	for name, c := range map[string]struct{ file, rest, at, want string }{
		"a connection to one": {moduletest.Lounge, "integrations: {lounge: {}}\nchat: {backend: lounge}\n", "", ""},
		"a connection to none": {moduletest.Desk, "integrations: {lounge: {}}\nchat: {backend: lounge}\n", "chat.backend",
			"conflicting settings: lounge is a connection to Acme Desk, which is no app that people talk on. " + own + ", since the company is connected to no app that people talk on"},
		"none of that name": {moduletest.Lounge, "integrations: {lounge: {}, team_talk: {module: lounge}}\nchat: {backend: slack}\n", "chat.backend",
			`value not in the allowed set: "slack" is no connection of the company's. ` + own + `, or name a connection to an app that people talk on: "lounge" or "team_talk"`},
		"nobody read it": {"", "integrations: {lounge: {}}\nchat: {backend: lounge}\n", "", ""},
		"called what Chatlet is": {moduletest.Lounge, "integrations: {chatlet: {module: lounge}}\nchat: {backend: chatlet}\n", "integrations.chatlet",
			"conflicting settings: chatlet is what a company writes for a tracker, a knowledge base or a chat that is no connection; call this connection something else"},
	} {
		got := map[string]string{}
		for _, p := range config.Problems(lounging(t, c.file, c.rest).Validate()) {
			if p.Path == "chat.backend" || p.Path == "integrations.chatlet" {
				_, said, _ := strings.Cut(p.Message, ": ")
				got[p.Path] = said
			}
		}
		want := map[string]string{}
		if c.at != "" {
			want[c.at] = c.want
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the refusals are\n%q\nwant\n%q", name, got, want)
		}
	}
}

// WHAT AN APP COULD ALSO BE is what the company has not made it: each job its module does, less
// those it was given.
//
// Mutations: offer a job another connection has to nobody; offer one the app can't do.
func TestWhatAConnectionCouldAlsoBe(t *testing.T) {
	t.Parallel()
	tracker, wiki, chat := config.Use{As: "work tracker", Setting: "tracker.backend"},
		config.Use{As: "knowledge base", Setting: "knowledge.backend"}, config.Use{As: "chat", Setting: "chat.backend"}
	both := module.Jobs{Tracker: &module.Tracker{}, Knowledge: &module.Knowledge{}}
	for name, c := range map[string]struct {
		does          module.Jobs
		tracker, wiki string
		want          []config.Use
	}{
		"nothing given to it":      {both, "", "", []config.Use{tracker, wiki}},
		"one given to it":          {both, "lounge", "", []config.Use{wiki}},
		"both given to it":         {both, "lounge", "lounge", nil},
		"one given to another":     {both, "other", "lounge", []config.Use{tracker}},
		"an app that only talks":   {module.Jobs{Chat: &module.Chat{}}, "lounge", "", []config.Use{chat}},
		"an app that does no such": {module.Jobs{CodeHost: &module.CodeHost{}}, "", "", nil},
	} {
		company := &config.Company{Tracker: config.Tracker{Backend: config.TrackerBackend(c.tracker)},
			Knowledge: config.Knowledge{Backend: config.KnowledgeBackend(c.wiki)}}
		if got := company.UsesLeft("lounge", &module.Definition{Jobs: c.does}); !slices.Equal(got, c.want) {
			t.Errorf("%s: it could also be %+v, want %+v", name, got, c.want)
		}
	}
}
