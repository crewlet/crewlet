package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/knowledgeapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
)

// wikiNode is a node whose company has its pages in an app, and what it was asked to do.
type wikiNode struct {
	base     knowledgeapi.Base
	lacking  []string
	imported []publish.Skill
	loaded   knowledgeapi.Skills

	// locked are the titles that the app does not write, kept the ids it does not delete, and
	// down are the requests that the node answers with a 500.
	locked, kept, down []string

	asked   []string
	written []publish.Page
}

func (n *wikiNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	what := r.Method + " " + r.URL.Path
	n.asked = append(n.asked, what)
	refuse := func(status int, code httpjson.Code, detail string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": string(code), "detail": detail})
	}
	if slices.Contains(n.down, what) {
		refuse(http.StatusInternalServerError, httpjson.CodeInternalError, "it broke")
		return
	}
	var answer any
	switch {
	case what == "GET /knowledge/base":
		answer = n.base
	case what == "GET /knowledge/spaces":
		answer = knowledgeapi.Spaces{Lacking: n.lacking}
	case what == "GET /knowledge/skills":
		answer = n.loaded
	case what == "GET /knowledge/skills/imported":
		answer = knowledgeapi.Imported{Skills: n.imported}
	case what == "PUT /knowledge/pages":
		var page publish.Page
		if err := json.NewDecoder(r.Body).Decode(&page); err != nil {
			refuse(http.StatusBadRequest, httpjson.CodeInvalidBody, err.Error())
			return
		}
		if slices.Contains(n.locked, page.Title) {
			refuse(http.StatusBadGateway, httpjson.CodeKnowledgeFailed, "the page is restricted")
			return
		}
		n.written = append(n.written, page)
		answer = publish.Outcome{ID: fmt.Sprintf("p%d", len(n.written)), Created: true, Unlabelled: []string{}}
	case strings.HasPrefix(what, "DELETE /knowledge/skills/"):
		if slices.Contains(n.kept, strings.TrimPrefix(what, "DELETE /knowledge/skills/")) {
			refuse(http.StatusBadGateway, httpjson.CodeKnowledgeFailed, "only an administrator may delete")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// did are the requests that changed something.
func (n *wikiNode) did() []string {
	return slices.DeleteFunc(slices.Clone(n.asked), func(what string) bool { return strings.HasPrefix(what, "GET ") })
}

func knowledgeCmd(t *testing.T, n *wikiNode, args ...string) (string, error) {
	t.Helper()
	server := httptest.NewServer(asEngine(n))
	defer server.Close()
	var out, errs bytes.Buffer
	err := runKnowledge(config.MapSource{apiTokenEnv: "t"}, append(args, "-api", server.URL), &out, &errs)
	return out.String(), err
}

func atlas() knowledgeapi.Base {
	return knowledgeapi.Base{Backend: "atlas", Title: "Atlas", SkillsContainer: "TS"}
}

// authored is a folder with one tool skill and two pages, the second under the first.
func authored(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"ENG/a-rollback.md": "---\nparent: Runbooks\n---\n\n# Rollback\n",
		"ENG/runbooks.md":   "# Runbooks\n",
		"skills/deploy.md":  "---\nkey: deploy\ntitle: Deploying\nsummary: How.\nphases: [execute]\ntrigger:\n  tool: deploy\n---\n\nTag it.\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// AN IMPORT WRITES A PAGE A REQUEST, a parent before what goes under it and with its id, and
// says what became of each. One that the app won't write costs no other, and the command
// fails for it.
func TestKnowledgeImportWritesEachPage(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas(), locked: []string{"Deploying"}}
	out, err := knowledgeCmd(t, n, "import", authored(t))
	if err == nil || !strings.Contains(err.Error(), "1 page could not be written") {
		t.Errorf("err = %v", err)
	}
	if len(n.written) != 2 || n.written[0].Title != "Runbooks" || n.written[1].Title != "Rollback" || n.written[1].Under != "p1" {
		t.Errorf("written: %+v", n.written)
	}
	for _, want := range []string{"3 pages for Atlas:", "skill  TS", "Created 2 pages:", "ENG/Rollback", "1 page FAILED:", "TS/Deploying: the page is restricted"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if slices.ContainsFunc(n.asked, func(what string) bool { return strings.Contains(what, "imported") }) {
		t.Error("a run without -prune looked for skills to delete")
	}
}

// NOTHING IS WRITTEN where the whole folder can't be: a space that is missing is named first,
// with every other, and an app that takes no pages says so.
func TestKnowledgeImportWritesNothingItCannotFinish(t *testing.T) {
	t.Parallel()
	closed := atlas()
	closed.Closed = "This company keeps its pages in Doclet."
	noSkills := atlas()
	noSkills.SkillsContainer = ""
	for name, tc := range map[string]struct {
		node wikiNode
		want string
	}{
		"missing spaces":   {wikiNode{base: atlas(), lacking: []string{"ENG", "TS"}}, "no space ENG, TS"},
		"no app":           {wikiNode{base: closed}, closed.Closed},
		"skills off":       {wikiNode{base: noSkills}, publish.ErrSkillsOff.Error()},
		"spaces not asked": {wikiNode{base: atlas(), down: []string{"GET /knowledge/spaces"}}, "it broke"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := knowledgeCmd(t, &tc.node, "import", authored(t), "-prune"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if did := tc.node.did(); len(did) != 0 {
				t.Errorf("it did %v", did)
			}
		})
	}
}

// A dry run asks what a real one does, and changes nothing.
func TestKnowledgeImportDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas(), imported: []publish.Skill{{ID: "9", Title: "The old way", Key: "retired"}}}
	out, err := knowledgeCmd(t, n, "import", authored(t), "-prune", "-dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if did := n.did(); len(did) != 0 {
		t.Errorf("it did %v", did)
	}
	for _, want := range []string{"ENG         Rollback", "Would delete 1 tool skill:\n  TS/The old way", "nothing was written or deleted"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	n.lacking = []string{"TS"}
	if _, err := knowledgeCmd(t, n, "import", authored(t), "-dry-run"); err == nil {
		t.Error("a dry run passed over a space that is missing")
	}
}

// -prune DELETES WHAT HAS NO FILE, and nothing else: not a skill whose page failed to be
// written this time, nor a page that can't be read as one.
func TestKnowledgeImportPrunesOnlyWhatHasNoFile(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas(), locked: []string{"Deploying"}, kept: []string{"8"}, imported: []publish.Skill{
		{ID: "6", Title: "Deploying", Key: "deploy"}, {ID: "7", Title: "Broken", Problem: "it has no key"},
		{ID: "8", Title: "Held", Key: "held"}, {ID: "9", Title: "The old way", Key: "retired"},
	}}
	out, err := knowledgeCmd(t, n, "import", authored(t), "-prune")
	if err == nil {
		t.Error("a page was not written, and the command ended well")
	}
	deleted := slices.DeleteFunc(n.did(), func(what string) bool { return !strings.HasPrefix(what, "DELETE ") })
	if !slices.Equal(deleted, []string{"DELETE /knowledge/skills/8", "DELETE /knowledge/skills/9"}) {
		t.Errorf("asked for %v", deleted)
	}
	for _, want := range []string{"Deleted 1 tool skill:\n  TS/The old way", `"Broken" can't be read`, "TS/Held has no file any more", "only an administrator may delete"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// A LIST THAT COULD NOT BE READ DELETES NOTHING, and a folder with no Markdown in it, which a
// mistyped path is, asks for no deletion at all.
func TestKnowledgeImportPrunesNothingItCannotJudge(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas(), down: []string{"GET /knowledge/skills/imported"}, imported: []publish.Skill{{ID: "9", Title: "Old", Key: "retired"}}}
	if _, err := knowledgeCmd(t, n, "import", authored(t), "-prune"); err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Errorf("err = %v", err)
	}
	empty := &wikiNode{base: atlas(), imported: n.imported}
	if out, err := knowledgeCmd(t, empty, "import", t.TempDir(), "-prune"); err != nil || !strings.Contains(out, "nothing was changed") {
		t.Errorf("an empty folder: %v\n%s", err, out)
	}
	for _, node := range []*wikiNode{n, empty} {
		if slices.ContainsFunc(node.asked, func(what string) bool { return strings.HasPrefix(what, "DELETE ") }) {
			t.Errorf("it deleted: %v", node.asked)
		}
	}
}

// A node that fails is no page's failure: the run ends there, and what was written is said.
func TestKnowledgeImportEndsWithTheNode(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas(), down: []string{"PUT /knowledge/pages"}}
	out, err := knowledgeCmd(t, n, "import", authored(t), "-prune")
	if err == nil || !strings.Contains(err.Error(), "it broke") || !strings.Contains(err.Error(), "ENG/Runbooks") {
		t.Errorf("err = %v", err)
	}
	if did := n.did(); len(did) != 1 || strings.Contains(out, "FAILED") {
		t.Errorf("it went on: %v\n%s", did, out)
	}
}

// RESYNC SAYS WHAT A NODE READS, and fails where a page that means to be a tool skill can't be
// read as one: nothing else shows it, since all that is missing is guidance.
func TestKnowledgeResyncSaysWhatANodeReads(t *testing.T) {
	t.Parallel()
	n := &wikiNode{loaded: knowledgeapi.Skills{Container: "TS", Pages: 3, Ordinary: 1, Loaded: []knowledgeapi.Loaded{{Key: "deploy", Title: "Deploying"}}}}
	out, err := knowledgeCmd(t, n, "resync")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "TS has 3 pages: 1 tool skill, and 1 page without one.") || !strings.Contains(out, "deploy") {
		t.Errorf("it says:\n%s", out)
	}
	n.loaded.Undecodable = []string{"Broken: it has no key"}
	if out, err = knowledgeCmd(t, n, "resync"); err == nil || !strings.Contains(out, "Broken: it has no key") {
		t.Errorf("a skill that doesn't load ended with %v:\n%s", err, out)
	}
	if did := n.did(); len(did) != 0 {
		t.Errorf("resync did %v", did)
	}
}

// A folder that isn't named is asked for, and a command that isn't there is refused.
func TestKnowledgeSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	n := &wikiNode{base: atlas()}
	if _, err := knowledgeCmd(t, n, "import"); err == nil || !strings.Contains(err.Error(), "name the folder first") {
		t.Errorf("err = %v", err)
	}
	if _, err := knowledgeCmd(t, n, "publish"); err == nil || !strings.Contains(err.Error(), `"publish"`) {
		t.Errorf("err = %v", err)
	}
	if err := runKnowledge(config.MapSource{}, nil, &bytes.Buffer{}, &bytes.Buffer{}); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("err = %v, want the help", err)
	}
	if len(n.asked) != 0 {
		t.Errorf("a node was asked %v", n.asked)
	}
}
