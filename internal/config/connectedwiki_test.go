package config_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A KNOWLEDGE BASE IS NAMED AND NEVER FOUND, as a tracker is: a wiki may be connected for
// its tools alone, beside Doclet.
//
// Mutations: take a connection that can be one for the knowledge base; leave the keys of its
// spaces at none.
func TestAConnectionHoldsThePagesOnlyWhereTheCompanySaysSo(t *testing.T) {
	t.Parallel()
	const connected = "integrations: {lounge: {}}\n"
	for name, c := range map[string]struct {
		rest    string
		backend config.KnowledgeBackend
		named   bool
	}{
		"connected alone": {connected, config.KnowledgeDoclet, false},
		"named":           {connected + "knowledge: {backend: lounge}\n", "lounge", true},
		"beside Doclet":   {connected + "knowledge: {backend: doclet}\n", config.KnowledgeDoclet, false},
		"on none":         {connected + "knowledge: {backend: none}\n", config.KnowledgeNone, false},
	} {
		company := lounging(t, moduletest.Shelf, c.rest)
		vendor, named := company.VendorKnowledge()
		if company.KnowledgeBackendFor() != c.backend || named != c.named ||
			named && vendor != (config.VendorApp{Name: "lounge", Title: "Acme Shelf"}) {
			t.Errorf("%s: the pages are in %q, and a connection %v (%+v)", name, company.KnowledgeBackendFor(), named, vendor)
		}
		var holds []config.Use
		if c.named {
			holds = []config.Use{{As: "knowledge base", Setting: "knowledge.backend"}}
		}
		if got := company.UsesOf("lounge"); !slices.Equal(got, holds) {
			t.Errorf("%s: it is used as %q, want %q", name, got, holds)
		}
		if skills := company.SkillsContainerKey(); (skills == "") != (c.backend == config.KnowledgeNone) {
			t.Errorf("%s: its tool skills are in %q", name, skills)
		}
	}
}

// WHAT IS NAMED HOLDS PAGES, and a refusal says what can be written instead.
//
// Mutations: take any connection; leave Confluence beside a wiki.
func TestAKnowledgeBaseWithoutPagesIsRefused(t *testing.T) {
	t.Parallel()
	const own = `Write "doclet", "confluence" or "none"`
	for name, c := range map[string]struct {
		file, rest string
		want       string
	}{
		"a connection that does": {moduletest.Shelf, "integrations: {lounge: {}}\nknowledge: {backend: lounge, scope: [ENG]}\n", ""},
		"one that does not": {moduletest.Backlog(), "integrations: {lounge: {}}\nknowledge: {backend: lounge}\n",
			"conflicting settings: lounge is a connection to Acme Desk, which is no app that keeps pages. " + own + ", since the company is connected to no app that keeps pages"},
		"none of that name": {moduletest.Shelf, "integrations: {lounge: {}}\nknowledge: {backend: notion}\n",
			`value not in the allowed set: "notion" is no connection of the company's. ` + own + `, or name a connection to an app that keeps pages: "lounge"`},
		"beside Confluence": {moduletest.Shelf, "integrations: {lounge: {}, confluence: {url: \"https://wiki.example.com\", token: \"${T}\", webhook_secret: \"${S}\"}}\n" +
			"knowledge: {backend: lounge}\n", "conflicting settings: Acme Shelf and integrations.confluence can't both run, because pages would be split between them. Remove one"},
	} {
		got := map[string]string{}
		for _, p := range config.Problems(lounging(t, c.file, c.rest).Validate()) {
			if strings.HasPrefix(p.Path, "knowledge") {
				_, said, _ := strings.Cut(p.Message, ": ")
				got[p.Path] = said
			}
		}
		want := map[string]string{}
		if c.want != "" {
			want["knowledge.backend"] = c.want
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the refusals are\n%q\nwant\n%q", name, got, want)
		}
	}
	company := lounging(t, moduletest.Shelf, "integrations: {lounge: {}}\nknowledge: {backend: lounge}\n")
	if held, title := company.ConfluenceHeldBy(), company.ConfluenceHeldByTitle(); held != "lounge" || title != "Acme Shelf" {
		t.Errorf("Confluence's place is held by %q, %q", held, title)
	}
}
