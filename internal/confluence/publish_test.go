package confluence_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/confluence"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
)

// A STATEFUL fake, unlike the canned-reply one the read-side tests use: an
// import is a sequence of reads and writes that have to agree with each
// other, and a server that answered the same thing twice would let a second
// run "create" a page the first one already made.
type wiki struct {
	*httptest.Server

	mu     sync.Mutex
	next   int
	pages  map[string]*wikiPage
	spaces map[string]bool
	// refuseLabel fails the label call, the one write whose failure must
	// not fail the page.
	refuseLabel bool
	// refuseWalk fails the space enumeration, which must stop a prune
	// rather than shrink it.
	refuseWalk bool
	// refuseDelete refuses the delete, so an orphan that stays is
	// reported rather than counted as pruned.
	refuseDelete bool
}

type wikiPage struct {
	ID      string
	Space   string
	Title   string
	Body    string
	Parent  string
	Labels  []string
	Version int
}

func newWiki(t *testing.T, spaces ...string) *wiki {
	t.Helper()
	w := &wiki{pages: map[string]*wikiPage{}, spaces: map[string]bool{}}
	for _, key := range spaces {
		w.spaces[strings.ToUpper(key)] = true
	}
	w.Server = httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.Close)
	return w
}

func (w *wiki) serve(rw http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var body json.RawMessage
	_ = json.NewDecoder(req.Body).Decode(&body)
	path := strings.TrimPrefix(req.URL.Path, "/rest/api")
	rw.Header().Set("Content-Type", "application/json")

	switch {
	case strings.HasPrefix(path, "/space/"):
		if !w.spaces[strings.ToUpper(strings.TrimPrefix(path, "/space/"))] {
			rw.WriteHeader(http.StatusNotFound)
			fmt.Fprint(rw, `{"message":"no such space"}`)
			return
		}
		fmt.Fprint(rw, `{}`)

	case strings.HasSuffix(path, "/label") && req.Method == http.MethodPost:
		if w.refuseLabel {
			rw.WriteHeader(http.StatusForbidden)
			fmt.Fprint(rw, `{"message":"labels are restricted"}`)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/content/"), "/label")
		var labels []struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(body, &labels)
		if page := w.pages[id]; page != nil {
			for _, label := range labels {
				page.Labels = append(page.Labels, label.Name)
			}
		}
		fmt.Fprint(rw, `{}`)

	case path == "/content" && req.Method == http.MethodGet:
		q := req.URL.Query()
		if title := q.Get("title"); title != "" {
			for _, page := range w.pages {
				if page.Title == title &&
					strings.EqualFold(page.Space, q.Get("spaceKey")) {
					fmt.Fprintf(rw, `{"results":[%s]}`, page.wire())
					return
				}
			}
			fmt.Fprint(rw, `{"results":[]}`)
			return
		}
		// The space walk.
		if w.refuseWalk {
			rw.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(rw, `{"message":"upstream is unwell"}`)
			return
		}
		var rows []string
		if q.Get("start") == "" || q.Get("start") == "0" {
			for _, id := range w.sortedIDs() {
				page := w.pages[id]
				if strings.EqualFold(page.Space, q.Get("spaceKey")) {
					rows = append(rows, page.wire())
				}
			}
		}
		fmt.Fprintf(rw, `{"results":[%s]}`, strings.Join(rows, ","))

	case path == "/content" && req.Method == http.MethodPost:
		var in struct {
			Title string `json:"title"`
			Space struct {
				Key string `json:"key"`
			} `json:"space"`
			Body struct {
				Storage struct {
					Value string `json:"value"`
				} `json:"storage"`
			} `json:"body"`
			Ancestors []struct {
				ID string `json:"id"`
			} `json:"ancestors"`
		}
		_ = json.Unmarshal(body, &in)
		w.next++
		page := &wikiPage{
			ID: fmt.Sprintf("p%d", w.next), Space: in.Space.Key,
			Title: in.Title, Body: in.Body.Storage.Value, Version: 1,
		}
		if len(in.Ancestors) > 0 {
			page.Parent = in.Ancestors[len(in.Ancestors)-1].ID
		}
		w.pages[page.ID] = page
		fmt.Fprint(rw, page.wire())

	case strings.HasPrefix(path, "/content/") && req.Method == http.MethodGet:
		page := w.pages[strings.TrimPrefix(path, "/content/")]
		if page == nil {
			rw.WriteHeader(http.StatusNotFound)
			fmt.Fprint(rw, `{"message":"no content with that id"}`)
			return
		}
		fmt.Fprint(rw, page.wire())

	case strings.HasPrefix(path, "/content/") && req.Method == http.MethodPut:
		id := strings.TrimPrefix(path, "/content/")
		var in struct {
			Title string `json:"title"`
			Body  struct {
				Storage struct {
					Value string `json:"value"`
				} `json:"storage"`
			} `json:"body"`
			Ancestors []struct {
				ID string `json:"id"`
			} `json:"ancestors"`
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		_ = json.Unmarshal(body, &in)
		page := w.pages[id]
		if page == nil {
			rw.WriteHeader(http.StatusNotFound)
			fmt.Fprint(rw, `{"message":"gone"}`)
			return
		}
		if in.Version.Number != page.Version+1 {
			rw.WriteHeader(http.StatusConflict)
			fmt.Fprint(rw, `{"message":"version must be incremented on update"}`)
			return
		}
		// A PUT CARRYING `ancestors` MOVES THE PAGE — that is how
		// Confluence re-parents, and a fake that ignored the key would
		// make a run that re-parented look like one that did not.
		if len(in.Ancestors) > 0 {
			page.Parent = in.Ancestors[len(in.Ancestors)-1].ID
		}
		page.Title, page.Body = in.Title, in.Body.Storage.Value
		page.Version++
		fmt.Fprint(rw, page.wire())

	case strings.HasPrefix(path, "/content/") && req.Method == http.MethodDelete:
		if w.refuseDelete {
			rw.WriteHeader(http.StatusForbidden)
			fmt.Fprint(rw, `{"message":"only a space admin may delete"}`)
			return
		}
		id := strings.TrimPrefix(path, "/content/")
		if w.pages[id] == nil {
			rw.WriteHeader(http.StatusNotFound)
			fmt.Fprint(rw, `{"message":"no content with that id"}`)
			return
		}
		delete(w.pages, id)
		rw.WriteHeader(http.StatusNoContent)

	default:
		rw.WriteHeader(http.StatusNotFound)
		fmt.Fprint(rw, `{"message":"no such route"}`)
	}
}

func (w *wiki) sortedIDs() []string {
	out := slices.Collect(maps.Keys(w.pages))
	// Insertion order is not stable across map walks; sorting keeps the
	// fake's answer the same on every run.
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (p *wikiPage) wire() string {
	labels := make([]string, 0, len(p.Labels))
	for _, name := range p.Labels {
		labels = append(labels, fmt.Sprintf(`{"name":%q}`, name))
	}
	body, _ := json.Marshal(p.Body)
	ancestors := ""
	if p.Parent != "" {
		ancestors = fmt.Sprintf(`{"title":%q}`, p.Parent)
	}
	return fmt.Sprintf(
		`{"id":%q,"title":%q,"type":"page","space":{"key":%q},`+
			`"body":{"storage":{"value":%s}},"version":{"number":%d},`+
			`"ancestors":[%s],"metadata":{"labels":{"results":[%s]}}}`,
		p.ID, p.Title, p.Space, body, p.Version, ancestors,
		strings.Join(labels, ","))
}

// seed puts a page into the space directly, the way a person writing in the
// UI would — with no label unless one is named.
func (w *wiki) seed(space, title, body string, labels ...string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.next++
	id := fmt.Sprintf("p%d", w.next)
	w.pages[id] = &wikiPage{
		ID: id, Space: space, Title: title, Body: body,
		Labels: labels, Version: 1,
	}
	return id
}

func (w *wiki) titles(space string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, id := range w.sortedIDs() {
		if page := w.pages[id]; strings.EqualFold(page.Space, space) {
			out = append(out, page.Title)
		}
	}
	return out
}

// parentOf is the page's ancestor id, or "" for a page at the space root.
func (w *wiki) parentOf(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if page := w.pages[id]; page != nil {
		return page.Parent
	}
	return ""
}

// reparent moves a page the way a person dragging it in the UI would.
func (w *wiki) reparent(id, parent string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if page := w.pages[id]; page != nil {
		page.Parent = parent
	}
}

func (w *wiki) labelsOf(id string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if page := w.pages[id]; page != nil {
		return append([]string(nil), page.Labels...)
	}
	return nil
}

func wikiClient(t *testing.T, w *wiki) *confluence.Client {
	t.Helper()
	c, err := confluence.NewClient(confluence.ClientOptions{URL: w.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// encoded is a page's Markdown as Confluence stores it.
func encoded(t *testing.T, markdown string) string {
	t.Helper()
	storage, err := confluence.StorageOf(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return storage
}

// skillPage is a tool skill as Confluence stores it.
func skillPage(t *testing.T, head, body string) string {
	t.Helper()
	return encoded(t, "```yaml\n"+head+"\n```\n\n"+body)
}

const deploySkill = "key: deploy\ntitle: Deploying\ntrigger:\n  tool: deploy\nphases: [execute]\nsummary: How to deploy."

// A PUBLISHED PAGE SAYS WHAT ITS FILE SAYS: rendered once, so that nobody reads a tag, and a
// tool skill comes back as the skill it was, whatever its head has in it.
func TestAPageIsStoredAsItsMarkdownRendersIt(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "TS")
	to := confluence.Publisher{Client: wikiClient(t, w)}
	head := deploySkill
	head = strings.Replace(head, "How to deploy.", `"a[b[0]]>1"`, 1)
	for _, text := range []string{"## First\n\n- Tag *it*.\n", "```yaml\n" + head + "\n```\n\n## First\n\n- Tag *it*.\n"} {
		done, err := to.Write(t.Context(), publish.Draft{Space: "TS", Title: "Deploying", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		stored := w.pages[done.ID].Body
		if strings.Contains(stored, "&lt;") || !strings.Contains(stored, "<li>") || !strings.Contains(stored, "<em>it</em>") {
			t.Errorf("the page is stored as %q", stored)
		}
		// Confluence reads XML, where the first `]]>` ends a section of characters.
		var page struct {
			Head string `xml:"structured-macro>plain-text-body"`
		}
		if err := xml.Unmarshal([]byte("<page>"+stored+"</page>"), &page); err != nil || page.Head != "" && page.Head != head {
			t.Errorf("the page's head is stored as %q, %v", page.Head, err)
		}
	}
	page, _, err := confluence.SkillPage(t.Context(), to.Client, "p2")
	if err != nil {
		t.Fatal(err)
	}
	skill, err := skills.Parse(page.Text, skills.Source{})
	if err != nil || skill.Key != "deploy" || skill.Summary != "a[b[0]]>1" || !strings.Contains(skill.Body, "Tag it") {
		t.Errorf("the skill comes back as %+v, %v", skill, err)
	}
}

// A page that is there is changed where it stands: the request says nothing of where, since
// one that did would move it.
func TestAPageThatIsThereIsChangedWhereItStands(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "ENG")
	to := confluence.Publisher{Client: wikiClient(t, w)}
	above := w.seed("ENG", "Runbooks", "<p>Top.</p>")
	made, err := to.Write(t.Context(), publish.Draft{Space: "ENG", Under: above, Title: "Deploying", Text: "One.", Labels: []string{"runbook"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.parentOf(made.ID); got != above {
		t.Fatalf("the new page is under %q", got)
	}
	w.reparent(made.ID, "")
	found, err := to.Titled(t.Context(), "ENG", "Deploying", "Nowhere")
	if err != nil || len(found) != 1 || found[0] != (publish.Listed{ID: made.ID, Title: "Deploying", Version: "1"}) {
		t.Fatalf("found %+v, %v", found, err)
	}
	if _, err := to.Write(t.Context(), publish.Draft{ID: made.ID, Version: found[0].Version, Space: "ENG", Title: "Deploying", Text: "Two."}); err != nil {
		t.Fatal(err)
	}
	if page := w.pages[made.ID]; !strings.Contains(page.Body, "Two.") || page.Version != 2 || page.Parent != "" {
		t.Errorf("the page is %+v", page)
	}
	if got := w.labelsOf(made.ID); !slices.Equal(got, []string{"runbook"}) {
		t.Errorf("the page carries %v", got)
	}
}

// SOMEBODY'S EDIT IS NOT WRITTEN OVER: Confluence refuses a change of an older version.
func TestAPageThatSomebodySavedMeanwhileIsLeft(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "ENG")
	id := w.seed("ENG", "Deploying", "<p>Theirs.</p>")
	w.pages[id].Version = 3
	_, err := confluence.Publisher{Client: wikiClient(t, w)}.Write(t.Context(), publish.Draft{ID: id, Version: "2", Title: "Deploying", Text: "Mine."})
	if !errors.Is(err, publish.ErrMoved) || w.pages[id].Body != "<p>Theirs.</p>" {
		t.Errorf("the write ended with %v, and the page says %q", err, w.pages[id].Body)
	}
}

// A LABEL THAT WON'T STICK COSTS NO PAGE, which is written and right by then.
func TestALabelThatWillNotAttachIsMissingFromTheAnswer(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "ENG")
	w.refuseLabel = true
	done, err := confluence.Publisher{Client: wikiClient(t, w)}.Write(t.Context(), publish.Draft{Space: "ENG", Title: "A", Text: "Hi.", Labels: []string{"runbook"}})
	if err != nil || len(done.Labels) != 0 || !slices.Equal(w.titles("ENG"), []string{"A"}) {
		t.Errorf("wrote %+v, %v: %v", done, err, w.titles("ENG"))
	}
}

// Only the pages that carry the label are listed, with what they say, and a list that could
// not be read is an error: as an empty one it would read as none left.
func TestOnlyThePagesWithTheLabelAreListed(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "TS")
	to := confluence.Publisher{Client: wikiClient(t, w)}
	id := w.seed("TS", "Deploying", skillPage(t, deploySkill, "Deploy carefully."), publish.SkillLabel)
	w.seed("TS", "By hand", skillPage(t, deploySkill, "Deploy carefully."))
	pages, err := to.Labelled(t.Context(), "TS", publish.SkillLabel)
	if err != nil || len(pages) != 1 || pages[0].ID != id || !skills.IsSkill(pages[0].Text) {
		t.Errorf("listed %+v, %v", pages, err)
	}
	w.refuseWalk = true
	if _, err := to.Labelled(t.Context(), "TS", publish.SkillLabel); err == nil {
		t.Error("a list that failed was given as one")
	}
}

// A page that is gone already is as good as deleted, and one that can't be is an error.
func TestAPageThatIsGoneIsDeleted(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "TS")
	to := confluence.Publisher{Client: wikiClient(t, w)}
	id := w.seed("TS", "Deploying", "")
	w.refuseDelete = true
	if err := to.Delete(t.Context(), id); err == nil {
		t.Error("a page that Confluence keeps was said to be deleted")
	}
	w.refuseDelete = false
	for range 2 {
		if err := to.Delete(t.Context(), id); err != nil {
			t.Error(err)
		}
	}
	if left := w.titles("TS"); len(left) != 0 {
		t.Errorf("still there: %v", left)
	}
}

// A space that isn't there is named before anything is written, and one that could not be
// asked about is no such space.
func TestTheSpacesThatAreMissingAreNamed(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "ENG")
	to := confluence.Publisher{Client: wikiClient(t, w)}
	if lacking, err := to.Lacking(t.Context(), []string{"ENG", "NOPE", "TS"}); err != nil || !slices.Equal(lacking, []string{"NOPE", "TS"}) {
		t.Errorf("missing are %v, %v", lacking, err)
	}
	w.Close()
	if lacking, err := to.Lacking(t.Context(), []string{"ENG"}); err == nil {
		t.Errorf("an instance that doesn't answer lacks %v", lacking)
	}
}

// The skill walk hands the registry the page's own version. Confluence numbers
// every edit, and a zero here is the value reserved for a backend that has no
// version concept, so a walk that dropped it recorded every skill as never
// edited.
func TestTheSkillWalkCarriesEachPageVersion(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "TS")
	id := w.seed("TS", "Deploying", skillPage(t, deploySkill, "Deploy carefully."))
	w.mu.Lock()
	w.pages[id].Version = 7
	w.mu.Unlock()

	pages, err := confluence.SkillPages(context.Background(), wikiClient(t, w), "TS")
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 {
		t.Fatalf("walked %d pages, want 1", len(pages))
	}
	if pages[0].ID != id || pages[0].Version != "7" {
		t.Errorf("page = id %q version %q, want id %q version 7", pages[0].ID, pages[0].Version, id)
	}
}

// ONE PAGE READ BACK is the same shape a walk gives, plus where the page lives
// now: a skill moved out of the skills space has to be recognised as having
// left, and a page that is gone has to be distinguishable from one that failed
// to read.
func TestASinglePageReadsAsTheWalkReadsIt(t *testing.T) {
	t.Parallel()
	w := newWiki(t, "TS", "HANDBOOK")
	id := w.seed("HANDBOOK", "Deploying", skillPage(t, deploySkill, "Deploy carefully."))
	client := wikiClient(t, w)

	page, space, err := confluence.SkillPage(context.Background(), client, id)
	if err != nil {
		t.Fatalf("SkillPage: %v", err)
	}
	if space != "HANDBOOK" || page.ID != id || page.Version != "1" {
		t.Errorf("read page %q version %q in %q, want %q version 1 in HANDBOOK",
			page.ID, page.Version, space, id)
	}
	if !strings.Contains(page.Text, "key: deploy") || strings.Contains(page.Text, "<") {
		t.Errorf("the page text is not the decoded skill: %q", page.Text)
	}

	_, _, err = confluence.SkillPage(context.Background(), client, "p404")
	if got := confluence.Status(err); got != http.StatusNotFound {
		t.Fatalf("a page that is gone read as status %d (%v), want 404", got, err)
	}
}
