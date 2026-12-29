package config_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A TRACKER IS NAMED AND NEVER FOUND: an app that keeps work may be connected for its tools
// alone, and its module may take the job up in an update, which moves nobody's work.
//
// Mutations: take a connection that can be one for the tracker; read one of the engine's own
// words for a connection.
func TestAConnectionIsTheTrackerOnlyWhereTheCompanySaysSo(t *testing.T) {
	t.Parallel()
	const connected = "integrations: {lounge: {}}\n"
	for name, c := range map[string]struct {
		rest    string
		backend config.TrackerBackend
		named   bool
	}{
		"connected alone":     {connected, config.TrackerWorklet, false},
		"named":               {connected + "tracker: {backend: lounge}\n", "lounge", true},
		"beside Worklet":      {connected + "tracker: {backend: worklet}\n", config.TrackerWorklet, false},
		"on none":             {connected + "tracker: {backend: none}\n", config.TrackerNone, false},
		"another one is":      {"integrations: {lounge: {}, eng: {module: lounge}}\ntracker: {backend: eng}\n", "eng", true},
		"nothing is anywhere": {"", config.TrackerWorklet, false},
	} {
		company := lounging(t, moduletest.Backlog(), c.rest)
		tracker, named := company.TrackerConnection()
		if company.TrackerBackendFor() != c.backend || named != c.named || named && tracker != string(c.backend) {
			t.Errorf("%s: the tracker is %q, and a connection %v (%q); want %q, %v",
				name, company.TrackerBackendFor(), named, tracker, c.backend, c.named)
		}
		var holds []config.Use
		if c.named {
			holds = []config.Use{{As: "work tracker", Setting: "tracker.backend"}}
		}
		if got := company.UsesOf(string(c.backend)); !slices.Equal(got, holds) {
			t.Errorf("%s: %q is used as %q, want %q", name, c.backend, got, holds)
		}
		if got := company.UsesOf("lounge"); c.backend != "lounge" && len(got) > 0 {
			t.Errorf("%s: a connection that is not the tracker is used as %q", name, got)
		}
	}
}

// WHAT IS NAMED KEEPS WORK, and a refusal says what can be written instead. A module nobody
// read is not refused for what is not known of it.
//
// Mutations: take any connection; refuse one nobody read; leave Jira beside a tracker.
func TestATrackerThatKeepsNoWorkIsRefused(t *testing.T) {
	t.Parallel()
	const own = `Write "worklet", "jira" or "none"`
	for name, c := range map[string]struct {
		file, rest string
		want       string
	}{
		"a connection that does": {moduletest.Backlog(), "integrations: {lounge: {}}\ntracker: {backend: lounge}\n", ""},
		"one that does not": {moduletest.Desk, "integrations: {lounge: {}}\ntracker: {backend: lounge}\n",
			"conflicting settings: lounge is a connection to Acme Desk, which is no app that keeps work. " + own + ", since the company is connected to no app that keeps work"},
		"none of that name": {moduletest.Backlog(), "integrations: {lounge: {}}\ntracker: {backend: linear}\n",
			`value not in the allowed set: "linear" is no connection of the company's. ` + own + `, or name a connection to an app that keeps work: "lounge"`},
		"installed alone": {moduletest.Backlog(), "tracker: {backend: lounge}\n",
			`value not in the allowed set: "lounge" is no connection of the company's. ` + own + ", since the company is connected to no app that keeps work"},
		"nobody read it": {"", "integrations: {lounge: {}}\ntracker: {backend: lounge}\n", ""},
		"beside Jira": {moduletest.Backlog(), "integrations: {lounge: {}, jira: {url: \"https://jira.example.com\", token: \"${T}\", webhook_secret: \"${S}\"}}\n" +
			"tracker: {backend: lounge}\n", "conflicting settings: Acme Desk and integrations.jira can't both run, because work would be split between them. Remove one"},
	} {
		got := map[string]string{}
		for _, p := range config.Problems(lounging(t, c.file, c.rest).Validate()) {
			if p.Path == "tracker.backend" {
				_, said, _ := strings.Cut(p.Message, ": ")
				got[p.Path] = said
			}
		}
		want := map[string]string{}
		if c.want != "" {
			want["tracker.backend"] = c.want
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the refusals are\n%q\nwant\n%q", name, got, want)
		}
	}
	company := lounging(t, moduletest.Backlog(), "integrations: {lounge: {}}\ntracker: {backend: lounge}\n")
	if held := company.JiraHeldBy(); held != "lounge" {
		t.Errorf("Jira's place is held by %q", held)
	}
}
