package engine

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

// THE CHART'S PROJECTS ARE THE TRACKER'S ALONE: a connection that keeps work beside it is
// asked about none of them, since the company's work is not there.
//
// Mutation: hand every connection the chart's projects.
func TestOnlyTheTrackersPassAsksAboutTheChartsProjects(t *testing.T) {
	t.Parallel()
	program := strings.Replace(moduletest.Backlog(), "tracker: {items:", "tracker: {by: program, items:", 1)
	program = strings.Replace(program, "\njobs:\n", "\nprogram: {protocol: 1}\njobs:\n", 1)
	for backend, want := range map[string][]string{"desk": {"ENG"}, "desk_eu": nil, "worklet": nil} {
		e := connectedEngine(t, "")
		var asked []string
		(&standInHost{Program: asktest.Program{"tracker_projects": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.ProjectsQuestion
			err := q.Into(&question)
			asked = append(asked, question.Keys...)
			return map[string]any{"projects": question.Keys}, err
		}}}).on(e)
		settings := `{url: "` + deskServer(t) + `", key: sk-1}`
		e.epoch.current.Store(revisedWith(t, e, moduletest.Installed, "integrations:\n  desk: {settings: "+settings+"}\n  desk_eu: {module: desk, settings: "+
			settings+"}\ntracker: {backend: "+backend+"}\nunits: [{name: Engineering, project: ENG}]\n", program))
		pass, ok := e.connectionPass("desk")
		if !ok {
			t.Fatal("the connection has no pass")
		}
		if _, err := pass.Run(t.Context(), setup.PassInput{WebhookBase: "https://crewlet.example.com", By: testParty}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(asked, want) {
			t.Errorf("with the work in %s it is asked about %q, want %q", backend, asked, want)
		}
	}
}

// LINKS TO ITEMS ARE DRAWN FOR EVERY APP THAT KEEPS WORK, the company's tracker or not:
// people write them either way. One whose settings have no answers yet has none.
//
// Mutation: draw the tracker's alone.
func TestLinksToItemsAreDrawnForEveryAppThatKeepsWork(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.modules = &modulekeep.Packages{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	e.epoch.current.Store(revisedWith(t, e, moduletest.Installed, `integrations:
  desk: {settings: {url: "https://desk.example.com"}}
  desk_eu: {module: desk, settings: {url: "https://eu.example.com"}}
  desk_new: {module: desk}
tracker: {backend: desk}
`, moduletest.Backlog()))
	of := func(host string) ModuleLinks {
		at := "https://" + host + ".example.com/tickets"
		return ModuleLinks{Title: "Acme Desk", Base: at, Forms: []module.Form{{Address: at + "/{key}", Shown: "{key}"}}}
	}
	if got, want := e.ModuleLinks(t.Context()), []ModuleLinks{of("desk"), of("eu")}; !reflect.DeepEqual(got, want) {
		t.Errorf("links are drawn as\n%+v\nwant\n%+v", got, want)
	}
}
