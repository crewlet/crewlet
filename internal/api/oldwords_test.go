package api_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/words/wordstest"
)

// A NEW ROUTE HAS THE WORD THE PAGE HAS (docs/reference/words.md), read off the
// App with everything mounted. Mutation: mount `GET /seats` in [api.App].
func TestNoRouteIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	app := everySurfaceApp(t)
	var names []wordstest.Name
	for _, pattern := range slices.Concat(app.Routes(), slices.Collect(maps.Keys(app.Policies()))) {
		method, path, named := strings.Cut(pattern, " ")
		if !named {
			method, path = "any", pattern
		}
		names = append(names, wordstest.Name{Kind: wordstest.Route, At: method, Text: path, In: "the API's routes"})
	}
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.Route: 600})
}
