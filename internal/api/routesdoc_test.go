package api_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE ARCHITECTURE PAGE NAMES EVERY ROUTE A NODE SERVES, AND ONLY THOSE.
//
// docs/concepts/architecture.md's two tables of the routes `ingress` terminates
// are what a reverse proxy is allow-listed from, and hand-kept. So each route of
// the App with every surface mounted ([everySurfaceApp]) is named by exactly one
// row, and each named route is mounted. A NAME COVERS WHAT IS BENEATH IT: a REST
// row names a prefix, the webhook row whole routes; a placeholder (`HANDLE`,
// `{token}`) stands for one segment, and the bare root names itself alone.
//
// Mutation: drop the `/link-hosts` row, mount a read under a prefix no row
// names, or name a route nothing mounts, and this names it.
func TestTheArchitecturePageNamesEveryRouteANodeServes(t *testing.T) {
	t.Parallel()
	rows := slices.Concat(routeRows(t, routesLead), routeRows(t, restLead))
	app := everySurfaceApp(t)
	mounted := slices.Concat(app.Routes(), slices.Collect(maps.Keys(app.Policies())))
	slices.Sort(mounted)
	served := map[string]bool{}
	for _, pattern := range slices.Compact(mounted) {
		path := servedPath(pattern)
		var naming []string
		for _, row := range rows {
			named := false
			for _, name := range row {
				if namesPath(name, path) {
					served[name], named = true, true
				}
			}
			if named {
				naming = append(naming, row[0])
			}
		}
		switch len(naming) {
		case 0:
			t.Errorf("the App mounts %s, and no row of %s's routes tables names it",
				pattern, routesPage)
		case 1:
		default:
			t.Errorf("%s is named by %d rows of %s's routes tables (the ones opening %s), "+
				"and a route is one row's", pattern, len(naming), routesPage,
				strings.Join(naming, ", "))
		}
	}
	for _, row := range rows {
		for _, name := range row {
			if !served[name] {
				t.Errorf("%s's routes tables name %s, which the App does not mount",
					routesPage, name)
			}
		}
	}
}

// A PATH OF THE REST PLANE IS A ROW OF ITS OWN, AND THE ROWS ARE IN BYTE ORDER,
// so two branches that each add a path change different lines. Mutation: swap
// two rows, name two paths in one, or move a path to the table above.
func TestTheRESTPathsStandInOrderOneARow(t *testing.T) {
	t.Parallel()
	var paths []string
	for _, row := range routeRows(t, restLead) {
		if len(row) > 1 {
			t.Errorf("%s: the row of %s names %s too: give each path of the REST plane a row of its own",
				routesPage, row[0], strings.Join(row[1:], ", "))
		}
		paths = append(paths, row...)
	}
	for _, wrong := range sourcetree.Misplaced(paths) {
		t.Errorf("%s, the REST plane's paths: %s", routesPage, wrong)
	}
	for _, row := range routeRows(t, routesLead) {
		for _, path := range row {
			first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
			if !slices.Contains(besideREST, first) {
				t.Errorf("%s names %s in its first table: give it a row of its own among the REST plane's paths, "+
					"or, where it is none of them, add %q to besideREST", routesPage, path, first)
			}
		}
	}
}

// besideREST is how the routes begin that are no part of the REST plane, which
// share the rows of the page's first table.
var besideREST = []string{
	"", "artifact", "box", "dashboard", "dictation", "favicon.ico", "git", "health", "mcp", "operator", "otlp",
	"ready", "static", "trips", "webhooks", "ws",
}

// routesPage is the page whose routes tables are held to the App, and
// routesLead and restLead what the paragraph above each opens with.
const (
	routesPage = "docs/concepts/architecture.md"
	routesLead = "**The routes `ingress` terminates.**"
	restLead   = "**The REST plane's paths**"
)

// backticked is one backticked span of a table cell.
var backticked = regexp.MustCompile("`([^`]+)`")

// routeRows reads the table below the paragraph that opens with lead: each row
// as the routes its first cell names, in backticks.
//
// A ROW THAT NAMES NO ROUTE FAILS rather than being skipped: skipped, its
// routes would read as named by nobody, and the failure would point at the
// App's routes rather than at the row this could not read.
func routeRows(t *testing.T, lead string) [][]string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(routesPage)))
	if err != nil {
		t.Fatalf("read %s: %v", routesPage, err)
	}
	_, after, found := strings.Cut(string(body), "\n"+lead)
	_, table, _ := strings.Cut(after, "\n\n")
	lines := strings.Split(table, "\n")
	if !found || len(lines) < 3 || !strings.HasPrefix(lines[0], "|") ||
		!strings.HasPrefix(lines[1], "|-") {
		t.Fatalf("%s has no table after %q, so this guard would read nothing",
			routesPage, lead)
	}
	var rows [][]string
	for _, line := range lines[2:] {
		if !strings.HasPrefix(line, "|") {
			break
		}
		cell, _, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
		var names []string
		for _, span := range backticked.FindAllStringSubmatch(cell, -1) {
			if !strings.HasPrefix(span[1], "/") {
				t.Fatalf("%s's table after %q names %q, which is not a path: %s",
					routesPage, lead, span[1], line)
			}
			names = append(names, span[1])
		}
		if len(names) == 0 {
			t.Fatalf("a row of %s's table after %q names no route in backticks: %s",
				routesPage, lead, line)
		}
		rows = append(rows, names)
	}
	if len(rows) == 0 {
		t.Fatalf("%s's table after %q has no rows", routesPage, lead)
	}
	return rows
}

// servedPath is the path a mounted pattern serves: its method dropped, and the
// `{$}` that pins a pattern to its own path read as that path.
func servedPath(pattern string) string {
	if _, path, method := strings.Cut(pattern, " "); method {
		pattern = path
	}
	return strings.TrimSuffix(pattern, "{$}")
}

// wildcardSegment is a path segment that stands for any one segment: a
// wildcard as the mux spells it (`{token}`), or as the page does (`HANDLE`).
var wildcardSegment = regexp.MustCompile(`^(\{[^}]+\}|[A-Z][A-Z0-9_]*)$`)

// namesPath reports whether a route the table names covers a path the App
// serves: the path is the named route or beneath it, with a wildcard segment
// of the name standing for any one segment of the path. The bare root covers
// itself alone, or it would cover every path there is.
func namesPath(name, path string) bool {
	named, served := pathSegments(name), pathSegments(path)
	if len(named) == 0 {
		return len(served) == 0
	}
	if len(served) < len(named) {
		return false
	}
	for i, segment := range named {
		if segment != served[i] && !wildcardSegment.MatchString(segment) {
			return false
		}
	}
	return true
}

// pathSegments is a path's segments, less the trailing slash that makes a
// pattern a subtree.
func pathSegments(path string) []string {
	if path = strings.Trim(path, "/"); path == "" {
		return nil
	}
	return strings.Split(path, "/")
}
