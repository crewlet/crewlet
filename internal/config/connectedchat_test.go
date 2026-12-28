package config_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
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

// A COMPANY CONNECTED TO A CHAT IS ON IT, as one that declares Slack is on that: nothing
// else says so. One that only installed it, whose module is no chat, or that says it talks
// elsewhere is not.
//
// Mutations: count a module by its category; count an installed one that nobody connected.
func TestAConnectionIsTheChatACompanyIsOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file, rest string
		backend    config.ChatBackend
		on         config.VendorChat
	}{
		"connected": {moduletest.Lounge, "integrations: {lounge: {}}\n", config.ChatVendor,
			config.VendorChat{Name: "lounge", Title: "Acme Lounge"}},
		"connected by another name": {moduletest.Lounge, "integrations: {team_talk: {module: lounge}}\n", config.ChatVendor,
			config.VendorChat{Name: "team_talk", Title: "Acme Lounge (team_talk)"}},
		"connected, and said": {moduletest.Lounge, "chat: {backend: vendor}\nintegrations: {lounge: {}}\n", config.ChatVendor,
			config.VendorChat{Name: "lounge", Title: "Acme Lounge"}},
		"installed alone":    {moduletest.Lounge, "", config.ChatChatlet, config.VendorChat{}},
		"connected, on none": {moduletest.Lounge, "chat: {backend: none}\nintegrations: {lounge: {}}\n", config.ChatNone, config.VendorChat{}},
		"connected to an app that is no chat": {strings.Replace(moduletest.Desk, "category: ", "category: chat #", 1),
			"integrations: {lounge: {}}\n", config.ChatChatlet, config.VendorChat{}},
		"connected, and nobody read what it does": {"", "chat: {backend: vendor}\nintegrations: {lounge: {}}\n", config.ChatVendor, config.VendorChat{}},
	} {
		company := lounging(t, c.file, c.rest)
		got, on := company.VendorChat()
		if company.ChatBackendFor() != c.backend || got != c.on || on != (c.on != config.VendorChat{}) {
			t.Errorf("%s: the company is on %q, and that is %+v (%v); want %q, %+v", name, company.ChatBackendFor(), got, on, c.backend, c.on)
		}
	}
}

// A COMPANY IS ON ONE CHAT, whoever makes it, and each refusal stands where an author can
// take one out, naming the other.
//
// Mutations: name both at one place; hold a company on no chat to it; refuse a vendor's
// before the module that is it was read.
func TestACompanyIsOnOneChat(t *testing.T) {
	t.Parallel()
	const (
		app     = "roles:\n  - name: Ann\n    integrations:\n      slack: {enabled: true, bot_token: \"${T}\", signing_secret: \"${S}\"}\n"
		oneChat = "a company talks with people on one chat, and "
	)
	for name, c := range map[string]struct {
		file, rest string
		refused    map[string]string
	}{
		"the engine's own beside it": {moduletest.Lounge, "chat: {backend: chatlet}\nintegrations: {lounge: {}}\n", map[string]string{
			"chat.backend": "Chatlet and integrations.lounge can't both run, because conversations would be split between them. Remove one"}},
		"two connections": {moduletest.Lounge, "integrations: {lounge: {}, team_talk: {module: lounge}}\n", map[string]string{
			"integrations.lounge":    oneChat + "integrations.team_talk is one too. Remove one of them",
			"integrations.team_talk": oneChat + "integrations.lounge is one too. Remove one of them"}},
		"beside Slack": {moduletest.Lounge, "integrations: {slack: {}, lounge: {}}\n", map[string]string{
			"integrations.slack":  oneChat + "integrations.lounge is one too. Remove one of them",
			"integrations.lounge": oneChat + "integrations.slack is one too. Remove one of them"}},
		"beside an agent's Slack app": {moduletest.Lounge, "integrations: {lounge: {}}\n" + app, map[string]string{
			"roles[0].integrations.slack": oneChat + "integrations.lounge is one too. Remove one of them",
			"integrations.lounge":         oneChat + "roles[0].integrations.slack is one too. Remove one of them"}},
		"a vendor's, and there is none": {moduletest.Lounge, "chat: {backend: vendor}\n", map[string]string{
			"chat.backend": "chat.backend: vendor needs integrations.slack, a seat carrying its own Slack app or a connection to a module that is a chat"}},
		"a vendor's, which nobody read": {"", "chat: {backend: vendor}\nintegrations: {lounge: {}}\n", nil},
		"two, on none of them":          {moduletest.Lounge, "chat: {backend: none}\nintegrations: {lounge: {}, team_talk: {module: lounge}}\n", nil},
		"one":                           {moduletest.Lounge, "integrations: {lounge: {}}\n", nil},
	} {
		got := map[string]string{}
		for _, p := range config.Problems(lounging(t, c.file, c.rest).Validate()) {
			if _, detail, conflict := strings.Cut(p.Message, config.ErrConflict.Error()+": "); conflict {
				got[p.Path] = detail
			}
		}
		if len(got) != len(c.refused) || !maps.Equal(got, c.refused) && c.refused != nil {
			t.Errorf("%s: the refusals are\n%q\nwant\n%q", name, got, c.refused)
		}
	}
}
