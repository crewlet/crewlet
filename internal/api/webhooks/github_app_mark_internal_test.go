package webhooks

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
	"testing/fstest"
)

// AN ENGINE BUILT WITHOUT ITS DASHBOARD STILL SHOWS THE GITHUB APP PAGE, only
// without the mark: the mark is read from the dashboard build (package
// static), which a checkout's `go build` does not have. Mutations, red: panic
// on a missing mark again; render the mark's element with an empty source.
func TestTheGitHubAppPageShowsTheMarkOnlyWhereTheBuildHasOne(t *testing.T) {
	t.Parallel()
	built := fstest.MapFS{"dashboard/crewlet-icon.svg": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}}
	if got := markFrom(built); !strings.HasPrefix(string(got), "data:image/svg+xml;base64,") {
		t.Errorf("a build with the mark reads it as %q, want a data: URL", got)
	}
	if got := markFrom(fstest.MapFS{}); got != "" {
		t.Errorf("a build without a dashboard reads a mark of %q, want none", got)
	}
	// Parsed afresh rather than cloned: html/template refuses to clone the
	// shared page once another case has rendered it.
	for _, c := range []struct {
		mark string
		img  bool
	}{{"", false}, {"data:image/svg+xml;base64,PHN2Zy8+", true}} {
		var out bytes.Buffer
		page := template.Must(template.New("github-app").Funcs(template.FuncMap{
			"mark": func() template.URL { return template.URL(c.mark) },
		}).Parse(githubAppTemplate))
		if err := page.Execute(&out, githubAppView{Heading: "App created"}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `class="mark"`); got != c.img {
			t.Errorf("with the mark %q the page shows its element: %v, want %v", c.mark, got, c.img)
		}
		if strings.Contains(out.String(), `src=""`) || strings.Contains(out.String(), `href=""`) {
			t.Errorf("with the mark %q the page names an empty source", c.mark)
		}
	}
}
